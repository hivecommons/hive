# Hive Labels and Control Signals: Stage labels: the pipeline state machine

Part of [Hive Labels and Control Signals](../labels-and-control-signals.md).

## Stage labels (`stage/NNN-*`): the pipeline state machine

On v6, when work a decision park depends on later merges or closes, Hive keeps
one `<!-- hive:park-recheck -->` note current with what changed and leaves the
park in place. On a park the hive applied itself (a contributor relay's park,
for example, where every label parking the issue is the hive's) the note needs
no review opt-in label and lists only changes the park text names or that the
project's own repositories merged; a park resting on a label a person applied
is asked as before. A note the write-back gate refuses is logged. See [When a park's premise moves](../maintainer-commands.md#when-a-parks-premise-moves).

Operator request ([#12429](https://github.com/hivecommons/hive/issues/12429)):
"the labeling of issues and prs has to give hints as to what stage the work is
in … the labels must be clear and reflect the state machine … this needs to be
dead simple." The hive therefore owns ONE ordered, mutually exclusive
`stage/NNN-slug` family shared by issues and PRs, an orthogonal `role/*`
family that answers "would the hive auto-merge this?", an orthogonal
`author/*` family that answers "who wrote this?", and one red health
marker (`stage/stalled`) that says nobody is working the item. Exactly one
`stage/*` stage label per open item; closed, merged or superseded items carry
none (terminal = no stage). (`stage/regressed` was retired in
[#12534](https://github.com/hivecommons/hive/issues/12534): the review loop
050 → 060 → 072 → 070 → 050 is the intended cycle, so a backward move is
recorded as a one-line stage comment and in the dashboard's transition
history, not as a label.)

The engine lives in `src/pkg/stagelabels` (the table, the reconciler plan, the
persisted stage timing) and `src/pkg/github/automerge/automerge_stage_labels.go`
(the mapping from each automerge lane's per-PR reason to a stage, applied once
per sweep cycle under the `hive:stage_labels` REST caller). Labels come from
the PR list payload the sweep already fetched and are written only when the
planned set differs from the current one, so an unchanged item costs nothing.

**One writer.** Every stage write — the PR lanes, the issue reconciler
(`src/pkg/github/issue_stage_labels.go`) and the claim-ledger hooks that
mirror a new claim onto the issue — goes through `stagelabels.Enforce` /
`EnforceStage` ([#12512](https://github.com/hivecommons/hive/issues/12512)).
When a write is due, Enforce re-reads the item first and plans from that
fresh label set, so a stage another writer placed since the cycle's snapshot
(a contributor claim landing seconds after the reconciler staged the issue
`010`) is replaced rather than joined, and any item found carrying two
`stage/NNN-*` labels is healed on the spot (`healed` in the reconcile log
lines). The claim hooks always re-read: they know the stage a claim implies
but not what the lanes think of the author tier or health, which they keep.
Per issue the hooks also run in ledger order, so a release's re-read always
follows its own claim's label writes rather than racing them
(hivecommons/hive#14201).

The contributor MCP queue (`src/pkg/contributorqueue`,
[#25286](https://github.com/hivecommons/hive/issues/25286)) plans the stage
moves an external agent's tool calls imply (claim, submit, release, park) and
refuses any edge the issue graph below does not draw, but it performs them
only through its `Store`. The hive's `Store`
(`src/pkg/github/contributor_store.go`) hands each `stage/*` write to the one
stage writer, which enforces it through `stagelabels.Enforce`, so the
single-writer rule still holds. It never moves an issue parked at
`stage/045-needs-decision`. The queue's ledger
comment also carries a
`<!-- hive:claim who=<sponsor>/<name> kind=contributor at=<RFC3339> until=<RFC3339> -->`
record, which the issue reconciler reads like any other claim marker, so the
reconciler derives the same `020` the queue wrote instead of replacing it. The
`at=` and `until=` fields are load-bearing: `at=` is restamped on every
heartbeat and bounds the claim's lifetime to the TTL from its last write, and a
record copied without them reads as lapsed. A claim can also end before its
TTL: when the holder has reported `frozen` through `report_usage` and the task
is takeover-eligible (High priority with the holder frozen for 48h, a due date
before its `resets_at`, or any due date while frozen with no reset), the reaper
returns the issue to `stage/010-actionable` and the ledger records
`ended (expired)` with `takeover-eligible: <reason>`. Only a current `frozen`
reading ends a claim early; an `ok`, `limited` or `unknown` reading, or a
`frozen` one that has lapsed, never does. The queue honours `hive:claim` and
contributor markers only in comments by the configured `LedgerAuthor` login (set it to the
same App bot login the reconciler trusts); a marker from any other account is ignored.

On a repository a hive-lite spoke serves (reef, school; `Options.HiveLite`,
[#25290](https://github.com/hivecommons/hive/issues/25290)) the stage labels
alone do not keep hive-lite's own workers off an item: those workers honour
only hive-lite's lease. There a claim first takes the lease through the relay
protocol (`src/pkg/hivelitequeue`) and does not write the claim if hive-lite
offers a different item. It leaves `hive-lite/actionable` in place, because
removing the label makes hive-lite close the item and restart it minutes after
the label returns. The claim's expiry is capped at the lease length
(`hivelitequeue.ClaimTTL`, 30 minutes) whatever the service TTL, and each
heartbeat renews the lease before it moves the expiry, so `stage/020-claimed`
never outlives the lease. `submit_work` reports the PR through the lease so
hive-lite adopts it, and records the report in the ledger comment, so a retry
does not report it twice. A release, or a block that does not need a person,
gives the lease back. A park for a person reports `task_failed`. The reaper
gives back the lease of a claim it ends, whether the claim lapsed or a usage
takeover ended it, so hive-lite offers the item again at once. `list_tasks`
there shows only what `hivelitequeue.Offerable` says the spoke would lease.

The lease lives in the memory of the writer that took it. If hive-lite reports
the lease lost, the claim ends and the issue goes back to `stage/010`. A writer
without the lease (another writer made the claim, or the writer restarted)
asks hive-lite for the item again. If hive-lite leases it, the old lease is
gone and the claim carries on under the new one. If hive-lite refuses, the
old lease still stands, so the writer leaves the claim alone and answers
`ErrLeaseElsewhere`. The claim then runs out no later than that lease.

The hub's label writes are also journaled against the item's `updated_at`
from the reconcile's fresh re-read (`Enforce`, above): the mutation journal otherwise treats "remove `stage/020`
from #N" as applied forever, so a label another writer put back could never
come off again — the reconciler kept logging the remove while GitHub kept
the label (hivecommons/hive#12443).

**Issue stages and PR stages are disjoint.** The stage table marks each
stage `Issue` or `PR` (never both): `010`–`040` are issue stages, `050`–`100`
are PR stages. Enforce clamps every write to the item's kind
(`Stage.For(stagelabels.IssueItem | PRItem)`): a PR stage asked of an issue
becomes `040-covered-by-pr`, an issue stage asked of a PR clears the stage,
and the reconcile log line carries `clamped=true` with the stage that was
asked for. An issue's pipeline therefore ends at `040` while its PR is open;
the covering PR's own stage is recorded in the issue's stage *reason* (`open
PR #N covers it (PR at 060-reviewed)`, in `/data/stage-labels.json` and the
dashboard), never as a second label. Before this rule the reconciler mirrored
the PR's stage onto the issue, which is how hivecommons/hive#12451 came to
wear `stage/010-actionable` + `stage/040-covered-by-pr` +
`stage/050-review-pending` at once and #12483 (covered by a PR that merely
referenced it) a lone `stage/050-review-pending`
([#12451](https://github.com/hivecommons/hive/issues/12451)).

### Numbering rules

- **Sparse, zero-padded, 3 digits.** GitHub sorts labels lexically, so the
  padding is what keeps `stage/100-…` after `stage/090-…`.
- **100 is always the merge queue.** New stages are inserted *between*
  existing numbers (e.g. `035`), never above 100.
- **Renaming or inserting a stage = edit ONE table**, `stagelabels.Table`.
  Stages are keyed in code by Go identifiers (`ReviewPending`, `MergeQueue`,
  …); the label string (number + slug), description, dwell and colour are all
  derived from that row. The reconciler treats any `stage/*` label not in the
  current table as stale and removes it, so a renumber ripples to every open
  item on the next cycle; the old labels can then be deleted from the repo.
- **Colours**: every `stage/NNN-*` label is the same hive amber `#f5a623`
  (the colour the retired `🐝 covered by PR` used) so the eye tracks the family
  across lists; `stage/stalled` `#d73a4a` is red; `role/*` is neutral grey
  `#6e7781` except `role/trusted` `#0e8a16`; `author/human` is the same grey,
  `author/clanker` purple `#8250df`, `author/hive` blue `#1d76db`; `dco`
  shares `role/trusted`'s green and `no-dco` shares `stage/stalled`'s red
  (same constants, so the pair reads as one family). The retired
  `stage/regressed` is stripped from any item the sweep sees and is no longer
  provisioned.
  The ensure-label step creates missing labels and PATCHes the colour of an
  existing one only when it differs from the table, once per repo per
  process — a PATCH keeps the label on every PR wearing it, so an existing
  pill is recoloured, never removed and re-added.

### The table

| Label | Applies to | Meaning | Expected dwell (then `stage/stalled`) |
|---|---|---|---|
| `stage/005-excluded` | issue | **Open, not on the ladder.** The explicit stage of an open issue the pipeline holds out on purpose — the board still reads it as ordinary open work (`Open · <reason>`), never as ejected from the pipeline: held (`hold`, `do-not-merge*`, the hive's `hive-pause/<id>`), blocked on an unmerged PR or outside blocker, a standing meta issue (a Dependency Dashboard, a hive advisory), work whose remainder a person's recorded decision holds, or an issue the project's issue filter sidelined (an exempt label, tracking, the project filter). The stage reason names which (`held: <label>`, `blocked …`, `standing meta issue, not work: <bucket>`, `decided; remaining work held for a person: …`, `outside the pipeline: filtered`). Before 005 existed these issues carried **no** stage label: they sat in no lane, were invisible to every stage-reading surface (the scanner band, the board filters) and permanently inflated the "no stage" count; the first sweep after the stage lands backfills every one of them, once, and logs each correction. It is bookkeeping, never a rung: the claim gate still refuses these issues by their own labels (the hold family and never-claim labels; `blocked` refuses only while the item it names is still open — read live from GitHub, an unbacked label is dropped before that refusal, hivecommons/hive#29179), nothing is claimable from 005 that those gates did not already refuse, no move onto it is a regression (a hold is a decision about where the issue belongs, not lost work), it has no dwell so it never stalls or nudges, and a workflow profile does not map it (it passes through like `none`). A held issue still reads "Open · hold" on the activity monitor, now beside its 005; only the terminal states stay stageless — a closed issue and a merged PR awaiting confirmation. The one-shot backfill is bounded by the sweep's own budget and idempotent (the second pass plans no write) | none |
| `stage/010-actionable` | issue | triaged; eligible for the hive to pick up. A human-filed issue without `needs-triage` counts as triaged by its trusted reporter, and an issue filed by one of this hive's own accounts, or by an author the reporter-trust predicate trusts is 010 even when it carries `needs-triage` | 24h |
| `stage/015-triage-needed` | issue | actionable, but no maintainer has looked at it yet. Derived instead of 010 only when the issue awaits a person's first look: an **untrusted** author's issue carries the awaiting label `needs-triage` (`reporter_trust.awaiting_label` default), or the issue sits in the #9665 gate's `reporter_triage` bucket (only untrusted reporters land there). Owner decision ([#13298](https://github.com/hivecommons/hive/pull/13298)): triage-needed is not a stage for hive agents and not for trusted humans. A triage bot such as Prow puts `needs-triage` on every new issue, so the label alone is not enough. These issues stay 010 with the label on: one filed by this hive's own accounts (its GitHub App, the configured `ai_author` and additional hive bot logins, a hive identity), which covers the self-reports the hive's App files; one from a human whose login is in `reporter_trust.trusted_logins` or whose `author_association` is in the reporter-trust trusted set (`reporter_trust.trusted_associations`, default `OWNER`, `MEMBER`, `COLLABORATOR`); and one from another App or bot whose login is in `reporter_trust.trusted_logins` (a bot's association never counts, so a third-party App such as `github-actions[bot]` stays held unless an operator lists it, and Prow's own bot can be trusted the same way). The trusted set applies whether or not the reporter-trust gate is enabled. An author the enumeration could not see (no login) is not trusted, so the label still holds that issue at 015. The hive does not remove the label from a trusted author's issue; the bot or a person owns it until a claim settles triage. There is no separate switch for this rule; it follows the reporter-trust trust settings. A **display and tracking state, not a gate**: the scanner and relay claim a 015 issue exactly as a 010 one; what keeps an untrusted reporter's issue from agents is the reporter-trust gate when it is enabled (the `reporter_triage` bucket) and the contributor skip list, which withholds an untrusted or unknown author's `needs-triage` issue. 015 lights the activity monitor's *Actionable* column as "Triage needed". `015 → 010` (a maintainer triages) is never a regression; `010 → 015` is a reclassification. Because 015 is not a gate, a claim settles triage: whenever the sweep (or an out-of-cycle claim fact) writes a stage of 020 or later — 020, 030, 040 or a PR-mirrored stage — it removes `needs-triage` in the same label write, and an open issue already at 020+ still wearing it is reconciled on the next sweep; the label survives at 010, 017, 018 and 045, which the table lets fall back to 015 (hivecommons/hive#14586). The hive removes it at most once per issue: if anything puts it back (a repository's own triage tooling such as Prow's `require-matching-label`, or a person), the hive leaves it on that issue from then on, logs that once, and remembers the yield across restarts (hivecommons/hive#18387). A covering PR outranks 015 the same way: when the duplicate-PR claim ledger holds an open PR that covers an untriaged issue, including one the reporter-trust gate holds in the `reporter_triage` bucket, the issue is `040-covered-by-pr` (unless that PR is a draft or carries a `do-not-merge` marker: such a PR is not a cover and the issue stays at 015). The issue sweep and the claim-ledger backfill read the same ledger claim and derive the same 040, so the label does not flip between 015 and 040 on every pass. Only the stage moves: the gate still keeps that issue off every agent queue until a maintainer adds an acceptance label, and when the PR closes unmerged the issue falls back to 015. The Open column is untouched: an issue with no stage stays "Open" | 24h |
| `stage/017-possible-existing` | issue | **Possibly exists · needs author.** The prior-art gate found something that looks like the request already (knowledge bead, setting, merged PR, closed issue, doc or code) and parked the issue with the findings; the author confirms the gap (`/hive decision proceed — <gap>`) or closes it (`/hive decision exists`, label `already-exists`). The label itself is the park signal and an issue-level hard suppress, so no agent claims it; clanker-filed parks auto-close after `runs.triage.prior_art.bot_close_ttl`; hive-filed issues never wear it ([#13575](https://github.com/hivecommons/hive/issues/13575)) | none |
| `stage/018-open-for-discussion` | issue | **Open for discussion.** An open issue labelled `proposal`, `kind/design` or `architecture discussion` with no live claim, or an unlabelled one whose title opens with `[RFC]` or `RFC:` (case-insensitive, after any leading emoji): what is left on it is a discussion, not agent work, so it is derived here instead of 010 / 015 and the activity monitor's *Actionable* column reads "Open for discussion", the caption naming the label. The stage reason is `open for discussion: <label>`, or `open for discussion: rfc title` when only the title marks it ([#18141](https://github.com/hivecommons/hive/issues/18141)). **Not a gate**: the claim gate does not refuse these labels, so a person's `/claim`, the contribute relay or an agent claim stages it 020 / 030 as on any issue; parks, holds, `blocked` and a covering PR outrank it as they do 010. An issue that carries `approved-direction` (a person's recorded decision, `/hive approve` included) is past discussion and is never derived here, whatever `proposal` label or RFC title it still wears: an approved RFC epic in rollout stays at 010 while its children are open (a decomposed parent keeps its normal stage), and an RFC without approval stays 018 ([#19573](https://github.com/hivecommons/hive/issues/19573)). Removing the label returns the issue to plain 010 derivation (never a regression), and a covering `Refs #N` PR that merges and leaves `hive/partially-addressed` lands it back here as progress ([#17150](https://github.com/hivecommons/hive/issues/17150)) | none |
| `stage/020-claimed` | issue | a live claim by anyone — a human, a relay contributor or a hive agent's `hive-open-issue claim` / start mark — with no PR evidence yet (replaces `claimed`, `hive/in-progress`) | 2h |
| `stage/030-pr-in-progress` | issue | the claimant has a PR under way: its `hive-open-pr --issues` request named the issue or its start marker named a branch / PR (`pr_started=true` on the `hive:claim` marker). A claim or start mark without that evidence — the scanner's bare `hive-open-issue claim` included — stays at 020 ([#13069](https://github.com/hivecommons/hive/issues/13069)). If the in-progress evidence includes an open Hive-authored PR, the issue-stage lane applies the same PR-link safeguard described for 040: default-branch PRs that fully address the issue get a `Fixes #N` trailer when missing, while partial or non-default-branch PRs get an issue stage-entry comment linking the PR and explaining GitHub's icon limitation. If the claiming PR has already merged, the issue leaves 030: full-fix claims close it with one `<!-- hive:closed-by-merged-pr pr=N -->` comment (checked before posting, so a close that fails after the comment is retried without a duplicate), while `Refs` / `Part of` claims move back to 010 with a partial-landed note. | 90m |
| `stage/040-covered-by-pr` | issue | an open PR covers it (replaces `🐝 covered by PR`), or — when the hive's PR only *references* the issue without a closing keyword (`Refs #N`) — "an open PR addresses part of it": the issue is still parked here but its stage reason and tracker caption say the remainder stays open when the PR merges ([#15008](https://github.com/hivecommons/hive/issues/15008)). Coverage is derived only from a closing reference in the PR body or commits, a hive claim-ledger entry, or an explicit hive marker — a bare cross-reference (an incident deferral comment, `see also`, a backlog link) never puts an issue here; the issue stays here while the PR is open (unless the PR can never merge, see the never-merge exception below) — the PR's own stage is named in the issue's stage reason, never written as its label ([#12451](https://github.com/hivecommons/hive/issues/12451)). For Hive-authored PRs on the repository default branch, the stage and claim-label sweeps append `Fixes #N` to the PR body when the PR appears to fully address the issue but lacks a closing keyword, so GitHub can show the Development sidebar link and issue-list PR icon. They also retrofit older Hive-authored default-branch PRs whose only claim line is `Refs #N` by rewriting that one keyword to `Fixes #N` once and stamping `<!-- hive:issue-link-fixed -->`; human-authored PR bodies are never edited. `Part of` / leave-open partial work and non-default-branch PRs get one issue stage-entry comment with the PR link and GitHub limitation instead. Merged full-fix claims close the issue; merged reference claims remove stale 040/030 and return the issue to 010 with a partial-landed note. An untriaged issue is 040 under such a PR as well, and so is one the reporter-trust gate holds (`reporter_triage`): the issue sweep reads the same claim-ledger entry the backfill does, so the two agree on 040 instead of one writing 015 and the other 040. The gate itself is unchanged and still keeps the issue off every agent queue. On such a gated issue the hive writes only the stage label: the closing-keyword repair and the stage-entry comment above are skipped, and the activity monitor does not report its `needs-triage` as a stale label (nor on any issue where the hive yielded that label). The stage is recomputed from the pull requests that are open now: when every remembered covering PR has ended (merged, or closed without merging) and none is open, the sweep releases the stale cover and restages the issue per its remaining ask — 045-needs-decision where a person owes the decision, 010-actionable for agent work, a `hive/partially-addressed` fall booked as progress — and never closes it; an issue carrying `hive/keep-open`, and a hive that sets `governor.labels.stage.covered_keep_open`, keeps the 040 rest ([#25910](https://github.com/hivecommons/hive/issues/25910)). **Never-merge exception ([#25907](https://github.com/hivecommons/hive/issues/25907)):** a PR that can never merge — a draft, or one carrying a `do-not-merge` or `do-not-merge/*` label — is not a cover, however it references the issue. The issue stays at its unclaimed stage (010, or 015/018 where those signals stand), or at 020/030 while someone holds a live claim, with the PR named in the stage reason only at 010 (the 015/018 and 020/030 reasons do not name it), and returns to 040 once the PR is marked ready and the marker comes off. | n/a (the PR carries health) |
| `stage/045-needs-decision` | issue | **the** issue-side park-for-a-person signal (owner decision, 2026-10-17: issues never wear `stage/085-needs-decision`; that stage is PR-only). Derived whenever the issue carries `needs-human` or a hard-suppress park label (`needs-spec`, the retired `needs-direction` / `needs-decision`, a pre-045 `stage/085-needs-decision`) **and no hold-class label** — a held issue (`hold`, `do-not-merge*`, the hive's `hive-pause/<id>`) is paused, not parked: it derives `stage/005-excluded` with a `held:` reason and the activity monitor shows it as "Open · hold" beside that stage, the reconciler replacing a 045 the hold caught it with ([#13012](https://github.com/hivecommons/hive/issues/13012)) — and written by the relay (`hive-open-issue --needs-decision`, or `label … stage/045-needs-decision`, the one issue stage label an agent may add) and by the dedupe/selfreport relays; the issue is outside the agent work queue (and off the good-first-issue list) until an eligible maintainer replies `/hive approve` / `/hive decision <text>`, which removes the park and adds `approved-direction`. On the ordinary un-park path, `needs-human` lifts regardless of whether Hive, a person or an unknown actor applied it, allowing 010 when no other gate remains ([#13075](https://github.com/hivecommons/hive/issues/13075)); keep or add `hold` to preserve the stop, and see the separate label-driven policy in the [`needs-human` reference](reference.md#needs-human). With `project.agent_issue_decision_policy: resolve` (default), Hive-authored non-risk engineering questions are not allowed to self-park here — the relay records `Decision taken by hive: …`, downgrades to `stage/010-actionable`, and audits the downgrade, while true parks include a `Risk: <category>` line naming security posture, data loss, irreversible/public-facing behaviour, governance/policy/licensing, spend, owner-only credentials/secrets/infra, or uninferable human intent; once `approved-direction` is on the issue the relay refuses an agent's re-park while the recorded decision is unchanged — the agent adds `needs-human` and `/unclaim`s instead; a lapsed claim on a parked issue never shows 030. A contributor verdict that parks here citing only the target repository's own confirmation gate ("AGENTS.md says offer a spec and wait", "confirm scope first") or a registered sibling checkout that is merely not cloned yet (`repo_location_missing`) is not a decision: the hub reclassifies it as idle, removes the label with a `<!-- hive:needs-decision-released kind=repo-local-gate -->` comment, and re-offers the issue once; the second such park on the same issue stays (`src/pkg/dashboard/contribute_gate_park.go`, `src/pkg/decisionpolicy`). Leaving 045 is never a regression. An issue still wearing 085 is re-staged to 045 by the reconciler in one write, and a one-shot startup sweep (`/data/issue-needs-decision-stage-v1.done`) catches issues the enumeration never sees (`src/pkg/github/issue_needs_decision_migration.go`) | none |
| `stage/040-covered-by-pr` | issue | an open PR covers it (replaces `🐝 covered by PR`), or — when the hive's PR only *references* the issue without a closing keyword (`Refs #N`) — "an open PR addresses part of it": the issue is still parked here but its stage reason and tracker caption say the remainder stays open when the PR merges ([#15008](https://github.com/hivecommons/hive/issues/15008)). Coverage is derived only from a closing reference in the PR body or commits, a hive claim-ledger entry, or an explicit hive marker — a bare cross-reference (an incident deferral comment, `see also`, a backlog link) never puts an issue here; the issue stays here while the PR is open (unless the PR can never merge, see the never-merge exception below) — the PR's own stage is named in the issue's stage reason, never written as its label ([#12451](https://github.com/hivecommons/hive/issues/12451)). For Hive-authored PRs on the repository default branch, the stage and claim-label sweeps append `Fixes #N` to the PR body when the PR appears to fully address the issue but lacks a closing keyword, so GitHub can show the Development sidebar link and issue-list PR icon. They also retrofit older Hive-authored default-branch PRs whose only claim line is `Refs #N` by rewriting that one keyword to `Fixes #N` once and stamping `<!-- hive:issue-link-fixed -->`; human-authored PR bodies are never edited. `Part of` / leave-open partial work and non-default-branch PRs get one issue stage-entry comment with the PR link and GitHub limitation instead. Merged full-fix claims close the issue; merged reference claims remove stale 040/030 and return the issue to 010 with a partial-landed note. The stage is recomputed from the pull requests that are open now: when every remembered covering PR has ended (merged, or closed without merging) and none is open, the sweep releases the stale cover and restages the issue per its remaining ask — 045-needs-decision where a person owes the decision, 010-actionable for agent work, a `hive/partially-addressed` fall booked as progress — and never closes it; an issue carrying `hive/keep-open`, and a hive that sets `governor.labels.stage.covered_keep_open`, keeps the 040 rest ([#25910](https://github.com/hivecommons/hive/issues/25910)). **Never-merge exception ([#25907](https://github.com/hivecommons/hive/issues/25907)):** a PR that can never merge — a draft, or one carrying a `do-not-merge` or `do-not-merge/*` label — is not a cover, however it references the issue. The issue stays at its unclaimed stage (010, or 015/018 where those signals stand), or at 020/030 while someone holds a live claim, with the PR named in the stage reason only at 010 (the 015/018 and 020/030 reasons do not name it), and returns to 040 once the PR is marked ready and the marker comes off. | n/a (the PR carries health) |
| `stage/045-needs-decision` | issue | **the** issue-side park-for-a-person signal (owner decision, 2026-10-17: issues never wear `stage/085-needs-decision`; that stage is PR-only). Derived whenever the issue carries `needs-human` or a hard-suppress park label (`needs-spec`, the retired `needs-direction` / `needs-decision`, a pre-045 `stage/085-needs-decision`) **and no hold-class label** — a held issue (`hold`, `do-not-merge*`, the hive's `hive-pause/<id>`) is paused, not parked: it derives `stage/005-excluded` with a `held:` reason and the activity monitor shows it as "Open · hold" beside that stage, the reconciler replacing a 045 the hold caught it with ([#13012](https://github.com/hivecommons/hive/issues/13012)) — and written by the relay (`hive-open-issue --needs-decision`, or `label … stage/045-needs-decision`, the one issue stage label an agent may add) and by the dedupe/selfreport relays; the issue is outside the agent work queue (and off the good-first-issue list) until an eligible maintainer replies `/hive approve` / `/hive decision <text>`, which removes the park and adds `approved-direction`. On the ordinary un-park path, `needs-human` lifts regardless of whether Hive, a person or an unknown actor applied it, allowing 010 when no other gate remains ([#13075](https://github.com/hivecommons/hive/issues/13075)); keep or add `hold` to preserve the stop, and see the separate label-driven policy in the [`needs-human` reference](reference.md#needs-human). With `project.agent_issue_decision_policy: resolve` (default), Hive-authored non-risk engineering questions are not allowed to self-park here — the relay records `Decision taken by hive: …`, downgrades to `stage/010-actionable`, and audits the downgrade, while true parks include a `Risk: <category>` line naming security posture, data loss, irreversible/public-facing behaviour, governance/policy/licensing, spend, owner-only credentials/secrets/infra, or uninferable human intent (exception: a Hive-filed create whose Summary asks a maintainer or owner to decide, confirm or accept [parks](../hive-open-issue.md#a-summary-line-that-asks-a-maintainer-parks-without-the-flag) with no `Risk:` line unless the policy is explicitly `resolve`, the agent did not pass `--needs-decision`, and the text names no risk category); once `approved-direction` is on the issue the relay refuses an agent's re-park while the recorded decision is unchanged — the agent adds `needs-human` and `/unclaim`s instead; a lapsed claim on a parked issue never shows 030. A contributor verdict that parks here citing only the target repository's own confirmation gate ("AGENTS.md says offer a spec and wait", "confirm scope first") or a registered sibling checkout that is merely not cloned yet (`repo_location_missing`) is not a decision: the hub reclassifies it as idle, removes the label with a `<!-- hive:needs-decision-released kind=repo-local-gate -->` comment, and re-offers the issue once; the second such park on the same issue stays (`src/pkg/dashboard/contribute_gate_park.go`, `src/pkg/decisionpolicy`). Leaving 045 is never a regression. An issue still wearing 085 is re-staged to 045 by the reconciler in one write, and a one-shot startup sweep (`/data/issue-needs-decision-stage-v1.done`) catches issues the enumeration never sees (`src/pkg/github/issue_needs_decision_migration.go`) | none |
| `stage/050-review-pending` | PR | review swarm requested/dispatched; awaiting a verdict for the current head (or CI still pending with no verdict) | 1h |
| `stage/060-reviewed` | PR | swarm verdict approve but a gate is still pending (CI running, or the soak clock on a head the lane has not admitted — the trust-blocked 090 path) | 30m |
| `stage/070-fixing` | PR | hive-owned repair: App/taken-over PR red, changes requested (by the swarm, or by a trusted human's **changes requested** review / `/hive decision <text>` on the current head — reason `human-changes-requested`, which also kicks the author agent with the text verbatim, [#13041](https://github.com/hivecommons/hive/issues/13041); a direction the *Let hive decide* delegate recorded is the hive's own, so on contributor and adopted PRs a trusted maintainer's APPROVED review of the same head submitted after it supersedes it and the head reads as approved, unless a person's changes-requested review stands on that head or was carried onto it over the hive's base merge; this holds for that head only, and a dismissal of the approval brings the direction back. On the hive's own PRs the self-authored sweep's existing rule applies to every recorded decision: a later trusted approval of the head supersedes it unless a changes-requested review stands on the head itself; see [hive-merge.md](../hive-merge.md#stage-labels)) or needs-rebase, **or** a non-App PR whose red head was caused by a hive-pushed commit that must be removed/re-homed; a hive agent is reworking it | 2h |
| `stage/071-needs-author` | PR | human-authored PR (`author/human`): CI red / changes requested / conflicting; the hive posted its diagnosis, the author must act. No nudge, no adoption — the person pushes or comments | 24h |
| `stage/072-returned-to-contributor` | PR | clanker PR (`author/clanker`, relay or external hive): CI red / changes requested / conflicting, or a fork head GitHub refused to update because the base changed `.github/workflows/` (`fork-workflow-update`, only on an approved, all-green head with nothing else owed: the nudge asks the relay to merge the base into its branch and push); the hive posted its diagnosis, the ball is in the contributor hive's court. (Briefly spelled `stage/072-needs-author` by [#12713](https://github.com/hivecommons/hive/pull/12713); the engine renames that label back in place) An author-owned row (its author is one of this hive's owners) with no live relay here, or whose author is a clanker identity, is also offered to the shared clanker lane (`source: rework_author_owned`, withheld as `owner_working` while the owner's own live clanker has it, as `in_flight` while a just-pushed head is still settling, and as `no_progress` once `hub.clanker_lane_no_progress_cap` clanker turns have ended on its current head without a push, or at once on a release whose `reason` is `not_writable` — a clanker that cannot push to the branch states it as the release `outcome` `not_writable`, which withholds the head at once under `pr_no_work_needed` instead ([#26624](https://github.com/hivecommons/hive/issues/26624)), under the simple workflow sometimes from its reporters only ([#28233](https://github.com/hivecommons/hive/issues/28233)); the same give-up applies to a hive-authored `stage/070-fixing` rework row, which tells it in its caption). | 24h |
| `stage/074-adopted-by-hive` | PR | the author (a clanker) was unavailable — relay offline, never registered, or silent past the grace (see below); the hive took the PR over: in place on the PR's own branch when it may push there (the scanner's red-PR fix kick rebases and fixes it), otherwise via `hive/adopt-<n>` and a superseding App PR that keeps the author's commits (the original closes automatically when the superseder merges, including when every commit pushed to it after the copy was taken is the hive's own; a later commit by anyone else leaves it open with a note). The review fixer never pushes to a superseded original's branch: fixes go to the copy. Adoption is an **ownership** state, not a CI state: the PR reads 074 for as long as the hive owns it — through its fixes going pending, green, reviewed or red again (074 outranks 050/060/070/071/072, and a 085 whose only cause is the review swarm's `requires_human` / decision request — the hive answers that on the superseding PR, so the original leaves the merge gate for the CI/Review column with an "Adopted → #N" pill in the adopting pass, never "Needs human decision" (hivecommons/hive#14975 → #14980, #14947 → #14977); a hold, sentinel alert, `needs-human` a person applied, fork-guard or manual-merge lane rule keeps 085) — and leaves 074 only at the merge gate (080/085/090/100), when the adoption is released, or to 085 `adoption-stalled:<reason>` when the head sat unchanged past the dwell with CI idle and a real blocker the hive cannot push past — a red optional check alone never counts unless the repo's auto-merge is off (a person merges there), the dwell waits while the fixer queue lists the head and no fixer kick has carried it yet (capped at four dwells; not applied when the fixer is unavailable), and the escalation releases back to 074 as soon as the reason clears (an in-place adoption with a blocking review finding re-homes to `hive/adopt-<n>` first instead; one with a squash-unsafe hive commit elects a merge commit on a `role/trusted` PR — `merge-method/merge` label, lane continues — and otherwise immediately re-homes to an App-authored superseder (`signoff-rehome`), preserving commits and sign-offs while changing squash attribution; loss of push access re-homes immediately, and idle rebase work re-homes after the dwell). For in-place adoption, a changed head must be linked to the App bot by GitHub commit metadata (the stage store only remembers heads that already passed that check); otherwise the hive treats it as a contributor push and hands the PR back (072 if red, else the normal path). Forgeable git author/committer names and emails never keep 074. A PR whose author holds **admin** or **maintain** on the repository is never adopted or re-homed (one cached permission read per repo and author per 10 minutes; a failed read is not cached and defers: no adoption, and an existing adoption is neither released nor re-homed until the read succeeds), and an adoption of such an author is released on the next pass, closing a still-open hive superseder with a note first. A fork PR is adopted in place when the hive can push to the fork's branch. One it cannot push to waits with its author at `072` (nudge and queued `fix-pr` task); after the `072` dwell (24h) since the nudge on that head, or at once while the author's relay is away past the adoption clock, the hive takes it over onto `hive/adopt-<n>` (a superseding App PR that keeps the author's commits) when every guard holds: the fork allows maintainer edits, the PR's own diff publishes no fenced-file change (a workflow or action file, the boundary guard's rule files, or a pinned workflow golden file, [#28724](https://github.com/hivecommons/hive/issues/28724)), a diff fence it trips (a test deletion) travels with the copy so the merge stays a person's, and no sentinel alert, hold (a `hold`-class label, a configured hold or a `hive-pause/<id>` pause; a gate label `ready-for-review`/`decision-needed` counts only when a person applied it — the hive's own gate does not hold its takeover, which only opens a copy PR that still goes through review, and one whose events cannot be read keeps counting (the takeover is re-read every pass, so a failed read fails closed), [#29441](https://github.com/hivecommons/hive/issues/29441)) or reviewer hand-off to a person (or a red check only the fork guard explains) stands. The security rule is narrowed, not dropped: a fork diff that edits any of them is still never published from the hive. A head that cannot be taken over parks at `085` as `adoption-stalled:fork-rehome-refused` with the exact reason (and the note names the guard). An in-place fork adoption that can no longer be finished on the fork's branch follows the same rules. | 3h |
| `stage/080-awaiting-merge-admission` | PR | nothing left for the author: CI green (no red check on the head, required or not), verdict approve, no modifiers — and the automerge lane has not admitted it yet (prefilter not evaluated for this head, labels not synced, lane tripped). A stall here means a lane problem, so the hive also posts one `<!-- hive:stage-stalled -->` comment with the lane's last skip reason | 30m |
| `stage/085-needs-decision` | PR | **PR-only** since the owner decision of 2026-10-17 (issues park at `stage/045-needs-decision`; before that this stage carried both, [#12683](https://github.com/hivecommons/hive/issues/12683)). A person owes a **decision**, not a merge: a `requires_human` swarm verdict (reason `reviewer-verdict:requires_human`), no reviewer configured, GitHub workflow approval is required for a trusted same-repo bot/App/clanker PR (`workflow-approval-required:<ctx>`); Hive has posted `/ok-to-test` and is waiting for the repo-local `hive-ok-to-test` workflow or a maintainer, or a human-only lane rule unrelated to trust (workflow-path edits, tests removed, human-merge path, reporter-trust hold), or an open issue the PR closes is held or parked (`linked-issue:hold:#N:<label>` / `linked-issue:needs-decision:#N:<label>`), or GitHub refused to update the branch from its base because the base changed `.github/workflows/` and the token the hive used lacks the workflows permission (`workflow-permission`: a person merges or rebases the base in and pushes, or grants the App Workflows: write if the installation lacks it), or the same refusal on a fork head of a person's PR, which the App cannot push workflow files to whatever it is granted (`fork-workflow-update`: the author, or a maintainer when "Allow edits by maintainers" is on, runs `gh pr update-branch` or merges the base in and pushes; projectbluefin/utah#1001). On an agent's PR (`author/clanker`, detected from the PR itself rather than only from the contributor registry) the same refusal goes to `stage/072-returned-to-contributor` instead, under the same reason, only when the branch update is all that is owed: the head's reviewer verdict is known and approves it (or a trusted person approved a `requires_human` on this head), the head's checks read green (some reported, none red, pending or missing, DCO not failing), no fork guard was read for the head, and there is no sentinel alert, hold-class label, `needs-human`, decision question or change request. Only for such a head the nudge comment asks the relay to merge the base into its branch and push, posts even when the relay is offline or not registered, and its last reminder says a maintainer is asked next rather than that the hive may adopt it; any other fork-workflow-update head is nudged exactly as before. A pass that lost the head's verdict (a split drain) keeps such a head at 072 when the record already has this same head there for the update and every other input still holds. Every other agent head (a verdict not known on a head not yet at 072, pending, changes requested, rejected or incomplete, any red check, a fork guard) takes the hand-off described here, routed by the head's evidence exactly as before. An approved head the agent does not update returns to that hand-off once it has spent the 072 dwell at 072 for this reason on this head (the clock is time at 072 for this reason on this head: any pass that sends the head elsewhere, a brief not-green check read included, restarts it, except the hand-off the lapse itself makes; a new head restarts it too; a zero 072 dwell falls back to the stage table's 24h): as `adoption-stalled:fork-rehome-refused` with the update named when the hive declined to adopt the fork after nudging its author, otherwise as `fork-workflow-update`, which the human route places by the head's evidence like any other (085 with this entry comment on a head still approved and green; 050 or 072 when the head says so). The sweep sends update-branch once per head and base after either refusal and keeps the reason until one of them moves. A trusted human's normal GitHub **Approve** review on the exact current head clears a `requires_human` verdict for any author kind/lane and records `reviewer-verdict:requires_human:human-approved@<login>`; a new head invalidates it. The stage pass reads that approval from the head's reviews before it forms the stage, on every pass (cached per head for 10 minutes), so it holds when no lane read it, such as for an author the contributor lane does not admit: the PR stays at `090` (or `060` while its checks or soak run) instead of flipping back to `085` on the passes where nothing had noted it. The owner's dashboard **Approve** clears it the same way: the App-posted `/approve` comment carries `<!-- hive:pr-approval head=<sha> by=<login> -->`, and the release reads it when the comment is App-authored and unedited, its `head=` is the current head, and its `by=` login passes the same trusted-merger check an Approve review's author does. A marker on an older head, for a non-merger, edited, or posted by anyone but the App releases nothing ([#19536](https://github.com/hivecommons/hive/issues/19536)). The same approval also clears the merge-lane review gate over any non-approved swarm outcome, a perspective's `changes_requested` included (the `review_evaluated` audit line records `human_approver` and `overrode`); without it, `changes_requested` / `reject` still require fixes or manual merge. Under `review.self_authored_decision_policy: resolve`, a Hive-authored PR's reviewer decision question parks here only when it matches a named risk class (`review.DecisionRiskClasses`: permissions/credentials, security, sensitive paths, data loss/irreversible, merge/trust policy, external side effects, licensing/legal, unverifiable) or carries `<!-- hive-decision-risk: high -->`; any other question is resolved by policy and recorded as an advisory reason on the approving aggregate. Hive-authored non-risk incomplete-fix reviews with concrete remediation are normalized to `changes_requested` at verdict load/aggregation time and by the stage-label detail selector, even when the finding was marked high severity; duplicate summary/changelog intent-alignment cleanup with a concrete trim/reword fix is included. Those PRs go to `stage/070-fixing`, not here. On a hive-authored PR the trusted human can also answer with a **changes requested** review on the head, or `/hive decision <what to change>`, which moves the PR to `stage/070-fixing` and kicks the author agent with the text verbatim ([#13041](https://github.com/hivecommons/hive/issues/13041)); `/hive decision <text>` on a PR the hive did not open gets one reply naming the review-side equivalents, unless the hive adopted that PR in place and can still push its branch: then the text is recorded for the hive's own fixer and the PR stays at `stage/074-adopted-by-hive`. One `<!-- hive:stage-needs-decision -->` comment on entry names what is owed, and for a hive-authored `requires_human` park names the two actions: approve the head to merge as-is, or request changes and the hive pushes the fix. A `requires_human` verdict does not hold the trusted-author lane unless `governor.review_gate.mode` is effectively `enforce` (see [Trusted-author auto-merge](../hive-merge.md#trusted-author-auto-merge)): such a PR still parks here for the reviewer's question, but the comment leads with *Needs a decision, but the hive will still merge this PR*, says the lane merges the head once its checks are green, and names the first `auto_merge.trusted_authors.exclude_labels` entry (`hold` by default) as the label that stops it, instead of *the automerge lane will not merge this unattended* and an Approve step. The lane says it will merge only after an evaluation that merged or stopped on a wait that ends in its merge (CI pending, a branch update, the merge queue or train), never on a conflict, dirty head, unsigned squash, release hold, fence or merge refusal, and the comment is edited in place once each time that changes on a head ([#19421](https://github.com/hivecommons/hive/pull/19421)). When the PR owes an approval (a `requires_human` verdict, or a workflow-path fence an approval releases) and also carries an open sentinel alert, the comment says one action answers both: **Approve** on the PR's Activity monitor row (or `approve` through the admin MCP's `repository.item_decision`) records the approval for the head and clears the alert's label, while a GitHub **Approve** review or a typed `/hive approve` / `/hive decision approve` reply approves but leaves the label for a maintainer to remove; once the approval is on record, the only step left for the alert is clearing its label (on GitHub, or **Confirm safe** on the row). When the park is a `hold`, the comment says who set it — *the `hold` label was set by the hive itself: reporter trust (issue #N by @X, contributor)* or *by @login* — and for a hive-set hold offers *release the hold* / *keep it* (hivecommons/hive#15020). **Sentinel alerts are gates; hold-class labels prevent an otherwise ready PR from reaching 090.** The column is the PR's real progress — CI running or red → CI / 070, changes requested → Review / 071 (a reviewer's `requires_human` question stays a decision here, on a person's own PR too, while the head is clean — a head that conflicts with its base takes the rework stage for its author kind within one sweep instead, [#20750](https://github.com/hivecommons/hive/issues/20750), [#26482](https://github.com/hivecommons/hive/issues/26482)), checks green and verdict approve (or no verdict required) → `085-needs-decision` with a hold, otherwise `090-ready-for-human-merge` — and the gate rides along as a pill (**Held · sentinel · confirm intent** / **Held · hold**) with the route reason ("a sentinel alert is open on this PR", "held by label `hold`") kept for the decision popover. The gate is still a hard merge stop: every lane and the dashboard's human-merge shortcuts refuse the merge on the label itself, never on the stage number, so a parked PR never merges unattended. `needs-human` keeps parking here (an explicit human ask, not a gate). When the PR leaves 085, to `stage/090-ready-for-human-merge` or any other stage, the hive edits its `<!-- hive:stage-needs-decision -->` comment in place (no new notification) to say it is superseded and name the stage the PR moved to, so the decision no longer reads as pending; a return to 085 rewrites it with the current question ([projectbluefin/server#653](https://github.com/projectbluefin/server/pull/653)) | none |
| `stage/090-ready-for-human-merge` | PR | the head has an approving reviewer verdict, green required checks, DCO, no conflicts and an elapsed soak; a person's merge is the remaining step. A hold-class label or standing human change request prevents this stage; the hold must be lifted or the reviewer must re-review or the review be dismissed. A sentinel alert remains a gate on the stage, and the entry comment names it. One `<!-- hive:stage-ready-for-human-merge -->` comment on entry carries the evidence. Read alongside the `role/*` and `author/*` labels. (Was `stage/090-needs-human` before [#12528](https://github.com/hivecommons/hive/issues/12528); the engine renames the GitHub label in place) | none |
| `stage/095-pre-merge-soak` | PR | lane admitted; the pre-merge soak window (`automerge.contributor_lane.soak_minutes`, default 30) is running before the merge is attempted. The dashboard shows it as **Soaking** on the merge-gate column with the time left; a quiet 095 past its dwell is a lane bug (the soak elapsed but the lane never promoted), so the stall note says so. 100 → 095 on a re-evaluation is a reclassification, not a regression | 45m (30m soak + 15m grace) |
| `stage/100-merge-queue` | PR | lane admitted and soak complete: merge-eligible, waiting for tide / the merge window. An optional check can still be red without sending the PR back to its author | 3h |

Dwell thresholds are overridable per slug under `governor.labels.stage.dwell`
(`review-pending: 1h`, `0` = never). The whole family is switched by
`governor.labels.stage.enabled` (default `true`); both are on the Settings →
Labels tab.

```mermaid
stateDiagram-v2
    direction LR
    [*] --> s005: issue held, blocked, a standing tracker, decided for a person, or sidelined by the issue filter
    [*] --> s010: issue triaged
    [*] --> s015: issue from an untrusted reporter (needs-triage / reporter_triage)
    [*] --> s018: proposal / kind/design / architecture discussion issue, or an RFC-titled one, with no live claim
    s005: 005 excluded
    s010: 010 actionable
    s015: 015 triage-needed
    s018: 018 open-for-discussion
    s020: 020 claimed
    s030: 030 pr-in-progress
    s040: 040 covered-by-pr
    s045: 045 needs-decision (issue)
    s050: 050 review-pending
    s060: 060 reviewed
    s070: 070 fixing
    s071: 071 needs-author
    s072: 072 returned-to-contributor
    s074: 074 adopted-by-hive
    s080: 080 awaiting-merge-admission
    s085: 085 needs-decision (PR)
    s090: 090 ready-for-human-merge
    s095: 095 pre-merge-soak
    s100: 100 merge-queue
    s010 --> s020: scanner / relay claim
    s010 --> s045: needs-human / park label (agent escalates)
    s010 --> s015: needs-triage added to an untrusted author's issue (reclassification)
    s015 --> s010: maintainer triages: triage/accepted, hive/verified-open or approved-direction added, or needs-triage removed (not a regression)
    s015 --> s020: scanner / relay claim (015 is not a gate; needs-triage removed in the same write, once — left on if anything puts it back)
    s015 --> s045: needs-human / park label (agent escalates)
    s010 --> s018: discussion label added to an unclaimed issue without approved-direction, or it is retitled as an RFC (reclassification)
    s018 --> s010: discussion label and RFC title removed (not a regression)
    s015 --> s018: discussion label added to an untriaged issue (reclassification)
    s018 --> s015: discussion label and RFC title removed on an untriaged issue (not a regression)
    s018 --> s020: a person, relay contributor or agent claims it (018 is not a gate)
    s018 --> s045: needs-human / park label
    s045 --> s018: /hive decision on a proposal that does not carry approved-direction
    s020 --> s018: claim released or lapsed with no PR on a proposal (not a regression)
    s030 --> s018: PR request failed / start mark lapsed with no PR on a proposal
    s040 --> s018: covering PR merged with Refs (hive/partially-addressed; progress, not a regression) or closed unmerged on a proposal
    s020 --> s045: claim lapses on a parked issue; report_blocked(needs-decision) on a fresh claim
    s030 --> s045: report_blocked(needs-decision) parks an in-progress issue
    s045 --> s010: eligible /hive approve or /hive decision (ordinary un-park; needs-human lifts for every applier; hold remains)
    s045 --> s015: park label removed by hand on an untriaged issue (approved-direction itself counts as triage, so /hive approve lands on 010)
    s020 --> s030: PR under way (hive-open-pr request or start marker naming a branch)
    s020 --> s040: PR opened straight from the claim
    s020 --> s010: claim released or lapsed with no PR (not a regression: 020 is a reservation, nothing was built)
    s020 --> s015: claim released or lapsed with no PR on an untriaged issue (not a regression)
    s030 --> s040: PR opened
    s030 --> s010: PR request failed / start mark lapsed with no PR
    s030 --> s015: PR request failed / start mark lapsed with no PR on an untriaged issue
    s030 --> s020: PR evidence lapsed while the claim is still held (backward hop, commented)
    s040 --> s010: covering PR closed unmerged with no live claim or start marker (backward hop, narrated on the PR; not a regression when the PR merged and left hive/partially-addressed)
    s040 --> s015: covering PR closed unmerged on an untriaged issue (backward hop, narrated on the PR)
    s040 --> s030: the agent is back on the covering PR (live claim with the PR under way; not a regression)
    s040 --> s020: covering PR closed while the claim is still held (backward hop, narrated on the PR)
    s040 --> s050: the PR takes over (issue stays 040)
    s050 --> s060: swarm approve
    s060 --> s080: CI green, author side done
    s080 --> s095: lane admits, soak window running
    s080 --> s100: lane admits, no soak / soak already complete
    s080 --> s070: current head red, changes requested or being rebased by the train (hivecommons/hive#15825; backward hop)
    s080 --> s050: new push: CI and verdicts owed again on the current head (hivecommons/hive#15825; backward hop)
    s095 --> s100: soak complete
    s100 --> s095: pre-095 record reclassified while still soaking (not a regression)
    s050 --> s070: hive PR red / changes requested
    s050 --> s071: human PR red / changes requested
    s050 --> s072: contributor PR red / changes requested
    s050 --> s085: swarm requires_human (reason reviewer-verdict:requires_human)
    s050 --> s085: swarm changes_requested on a PR another bot opened and regenerates (reason bot-author:finding)
    s060 --> s070: new head red
    s095 --> s070: new head red during the soak (backward hop, commented)
    s095 --> s072: contributor head red during the soak (backward hop, commented)
    s100 --> s070: new head red (backward hop, commented)
    s100 --> s072: contributor head red (backward hop, commented)
    s100 --> s085: merge queue failed the same head twice on the same base tip, or a slow retry failed (native-merge-queue-rejected-repeatedly)
    s070 --> s050: fixed head pushed
    s070 --> s085: the hive's adoption copy (hive/adopt-N) still conflicts with the base after the fixer's two rebase-resolve attempts (rebase-failed-twice)
    s071 --> s050: author pushes a new head
    s072 --> s050: author pushes a new head
    s072 --> s074: contributor agent unavailable (offline / unregistered / grace), adopted in place or superseded
    s072 --> s085: adoption due on an unchanged head sent back for the review's asks, but the author replied on the PR after the nudge (author-replied-after-nudge)
    s074 --> s080: in-place fix green and approved (adoption outranks 050/060; the merge gate takes it)
    s074 --> s095: lane admits the hive's head, soak running
    s074 --> s100: lane admits the hive's head, soak complete
    s074 --> [*]: superseder merged (original closed); close_first (default) closes the original in the adopting pass instead
    s074 --> s085: close-first copy closed unmerged or red at two heads → original reopened, adoption-copy-failed
    s074 --> s085: the superseding copy still conflicts with the base after the fixer's two rebase-resolve attempts (adoption-stalled:rebase-failed-twice; Adopt into fresh branch / Close as superseded)
    s074 --> s072: superseder closed unmerged, or contributor pushed over an in-place adoption (handed back; 050 if that head is green)
    s074 --> s085: adopted head unchanged past the dwell with CI idle and a real blocker the hive cannot push past (adoption-stalled:<reason>; a red optional check alone counts only where auto-merge is off), or the re-home failed
    s085 --> s074: the adoption-stalled reason cleared (CI re-ran, check green, verdict landed); escalation released
    s085 --> s074: a 085 that is only the review swarm's requires_human yields to a live adoption in the adopting pass (the hive answers on the superseder); a hold, sentinel, needs-human a person applied, fork guard or manual-merge lane rule keeps 085
    s050 --> s085: hold / sentinel / human-only lane rule
    s060 --> s090: untrusted tier, head otherwise mergeable, soak elapsed
    s085 --> s090: hold lifted / alert cleared, head mergeable
    s090 --> s085: hold or sentinel alert added
    s090 --> s050: new head pushed (verdict pending)
    s090 --> s072: head red / DCO missing / conflicts
    s085 --> s072: head red / DCO missing / conflicts
    s085 --> s070: hive PR, trusted human changes_requested review or /hive decision (author agent kicked)
    s085 --> s050: decisions.one_rule enforce: a park for a linked issue's decision is lifted (the issue is asked, not the PR)
    s085 --> s060: decisions.one_rule enforce: the same park lifted on an approved head
    s090 --> [*]: maintainer lgtm+approve → merged
    s100 --> [*]: merged (labels removed)
```

**Umbrella and owner-only issues have no stage of their own.** An umbrella or tracker issue (and an issue that waits on a person) keeps whatever stage the engine derives (`010`, `018`, `040`, `045`) and stays actionable for the owner and the hive; it is shown with a derived **Umbrella · owner** or **Owner only** pill and is never handed to a contributor relay (`hub.contribute_umbrella`, [reference](reference.md#umbrella-also-tracker-epic-meta-tracker----hiveumbrella----human-only)). A dedicated `stage/0NN-umbrella` label was considered and not added: a stage is keyed in the engine table, the transition table, the dashboard column and filter vocabulary and every stage-aware harness (the `018` change touched more than fifty files), and the umbrella property is orthogonal to pipeline progress (a decomposed parent is still `010` while it waits on children and `040` while a PR covers it). The pill reads the same rules the contributor gate uses, so nothing can disagree. Because an umbrella is not a tracking archive, it is closable and closing it removes its stage labels like any other close.

#### The regressed marker: when it is set, when it clears

The dashboard's `regressed` chip and the `<!-- hive:stage-regressed -->`
stage comment both come from one per-item flag in the stage store
(`Record.RegressedFrom`, `src/pkg/stagelabels/store.go`), never from a GitHub
label (`stage/regressed` is retired and stripped on sight). Its lifecycle:

- **Set** by `Store.Observe` when a hop is a regression under
  `IsRegression(from, to)`: a numerically backward hop *except* the drawn
  exceptions above. Leaving a reservation is never a regression (020 → 010 /
  015 on a lapsed or released claim — nothing was built); 030 → 020 is the
  claim's PR evidence flickering (the issue is still claimed), not a fall;
  040 → 030 is the agent back on its PR; leaving 015, 045, 085, 090 and
  100 → 095 are reclassifications. A fall that is **progress** — 040 → 010
  because the covering PR merged and left `hive/partially-addressed` — is
  never booked either (`Decision.Progress`, `Store.ObserveProgress`).
- **Kept** across a same-stage re-observation and across a backward hop that
  is itself not a regression (a 040 → 020 fall followed by 020 → 010 stays
  regressed: the item has not moved ahead yet).
- **Cleared** by the first forward hop of any size (not only by climbing back
  to the stage it fell from), by a progress fall, or when the rule changes so
  the recorded fall no longer counts (old records heal on their next
  observation). The clear happens in the same tick that applies the new
  stage label, and the dashboard stops drawing the chip on its next
  `GET /api/stage-tracker` (`regressed_from` is absent, the modifier gone).

How the chip renders depends on whether a person is in the loop. On a
hive-driven stage with no human-gate modifier (`hold`, `needs-human`,
`needs-decision`, `needs-rebase`, `blocked`, `stalled`) and off the
human-gated stages (045 / 071 / 072 / 085 / 090), it draws as a muted,
dashed `stage reset` pill (`stage reset by push` when a new head caused the
fall) whose hover text names the fall and ends "the hive is
handling it — no action needed; clears on the next forward step", and the
row stays out of **Needs attention** and keeps its ordinary headline. Only a
regression on a human-gated row keeps the red `regressed` pill and the
"Sent back" headline — red means someone has to act
([#14570](https://github.com/hivecommons/hive/issues/14570): freshly
filed issues whose claim lapsed wore a red `regressed` that read as a call to
action).

### How an issue's stage is decided

The enumeration cycle already sorts every open issue into a work bucket
(actionable, live claim, in-progress start mark, covered by an open PR,
filtered …) before the scanner kicks anything. `src/pkg/github/issue_stage_labels.go`
(`SyncIssueStageLabels`, REST caller `hive:issue_stage_labels`) runs once per
cycle after the claim guards and the in-progress sweep, so the buckets are
final, and maps each row ([#12436](https://github.com/hivecommons/hive/issues/12436)):

| Enumeration bucket | Stage |
|---|---|
| carries `hive/likely-done` (a PR merged, awaiting confirmation) | no stage — every hive-owned label removed, timing forgotten |
| actionable (no claim, no PR) | `010-actionable` |
| actionable but awaiting a person's first look (an untrusted or unknown author's issue carrying needs-triage, or the reporter_triage bucket) | `015-triage-needed` |
| actionable, carrying needs-triage, filed by one of this hive's own accounts, or by an author the reporter-trust predicate trusts | `010-actionable` |
| live claim (`<!-- hive:claim … -->` marker / ledger) by anyone — a human, a relay contributor, or one of the hive's own agents (`hive-open-issue claim`, the in-progress start mark) — with **no PR evidence** | `020-claimed` |
| live claim whose marker carries `pr_started=true` — the holder's `hive-open-pr --issues` request named the issue, or its start comment's `<!-- hive:start branch=<name> -->` / `pr=<n>` marker named where the PR lives (`claims.Claim.PRStarted` / `stageengine.ClaimFact.PRStarted`) | `030-pr-in-progress` — the label promises a PR, so a bare agent claim never wears it ([#13069](https://github.com/hivecommons/hive/issues/13069)) |
| covered by an open PR, PR not yet staged by the automerge sweep | `040-covered-by-pr` |
| covered by an open PR the sweep has staged (≥ 050) | still `040-covered-by-pr`; the reason reads `open PR #N covers it (PR at <stage>)`. `050`+ are PR-only stages and never land on an issue ([#12451](https://github.com/hivecommons/hive/issues/12451)) |
| reporter triage (human-filed, held by the #9665 gate until the triage label lands) | `015-triage-needed`, or `040-covered-by-pr` while the duplicate-PR claim ledger holds an open PR that covers it (the claim that buckets an admitted issue `claimed_by_pr`, red and stale PRs excepted); the gate still withholds it from agents either way |
| exempt / filtered / advisory / dependency dashboard | `005-excluded` — the stage reason names which (`held: <label>`, `outside the pipeline: filtered`, `standing meta issue, not work: <bucket>`) |
| filtered by `project.issue_filter.require_labels` (reason `Project issue filter`) | `005-excluded`, reason `outside the pipeline: filtered` — the filter is the admission gate, and the issue stays out of the actionable queue, governor counts and kick prompts until a required label lands. An out-of-cycle fact that reports the issue actionable (`/hive approve`, a claim release, a covering PR closed) is checked against the filter too, so it writes no 010/015 for the sweep to strip. An accepted `/hive approve` / `/hive decision` still takes `stage/045-needs-decision` off such an issue: the decision ends the park whether or not the filter admits the issue. The un-park reply reports a stage label as removed only when a re-read after the stage engine ran no longer finds it, and says the issue is still outside the agent queue and names the required label(s) that would admit it. The blocked sweep's unblocked notes say "re-triaging", never "actionable again" |
| a tracker (`roadmap` / tracker label, title or task list) every listed item of which is delivered by an open or merged PR, with no claim and no PR of its own | `040-covered-by-pr`, reason `every listed item is covered by an open or merged PR`: it waits on its items and offers no work. An issue labelled `hive/partially-addressed` rests here only when it is a [tracker](../simple-workflow.md#what-a-tracker-is); a `roadmap` or `audit` label alone does not keep it ([#22571](https://github.com/hivecommons/hive/issues/22571)). An unticked box that names no issue or PR is work that remains, so the tracker stays at `010-actionable`, unless a `close_when` list says exactly what counts ([#26682](https://github.com/hivecommons/hive/issues/26682)) |
| the same tracker, or an issue carrying `hive/likely-done`, with a **standing owner direction** — a recorded `/hive approve` / `/hive decision` (the `approved-direction` label plus Hive's "Decision:" reply, and no maintainer decision command or explicit withdrawal after it) that nothing newer has covered | `010-actionable` (`015-triage-needed` while untriaged), reason `owner direction given: offered with the direction until a pull request opened after it covers the issue`. The direction outranks only those two rests: a hold, a block, a park, a live claim and an open covering PR are staged as in the rows above. It is spent once a pull request opened after it (open or merged), or a `no_work_needed` verdict recorded after it, covers the issue; the stage record remembers that (`direction_at` / `direction_answered_at`), so the issue rests again and stays rested after the PR leaves the claim ledger, until a newer direction. The scanner lane and the contributor queue read the same record, so they offer exactly the issues this row stages ([#25980](https://github.com/hivecommons/hive/issues/25980); see [A direction makes the issue work](../maintainer-commands.md#a-direction-makes-the-issue-work)) |
| **decomposed parent** — an issue with tracked child issues (GitHub sub-issues the relay linked with `parent: N`; see below) | keeps the stage the rows above give it while any child is open, **never `stage/stalled`**; once every child is closed the parent is **closed as completed** by the sweep unless it is an epic/hold, was reopened by a person, or the repo disables it ([#12857](https://github.com/hivecommons/hive/issues/12857)) |

**An issue the hive answered without a PR.** An agent that answers an issue
with no pull request ("no code change can fix this; the owner decides") is
told to park it with `hive-open-issue comment … --needs-decision`. If it posts
a plain comment instead, the issue would sit at `010-actionable` while the
agent never returns to it (hivecommons/hive#16947). The sweep parks it for the owner.
This happens once the issue is `stage/stalled` at 010, and only when all of these hold:

- nothing claims or covers it, it is not held, and it delegates no work;
- the newest comment on it is the hive's own agent speaking, after the issue
  reached 010. The hive's bookkeeping comments (status card, menus, notes) do
  not count, and a person's later comment leaves it alone;
- the hive's answer leaves the decision with the owner: it neither says the
  issue waits for another issue or pull request nor lists work still to do.
  An answer that waits on another item or leaves work undone keeps the issue
  at 010 for an agent, re-checked on the usual hourly pass; once an item it
  waited for closes, the work is an agent's again (hivecommons/hive#28739).

The sweep posts a note linking that answer, with `Option A: close it` and
`Option B: keep it open` with instructions. It then parks the issue the way
the relay parks a `--needs-decision` comment, so it moves to
`stage/045-needs-decision`, appears on Your Turn and gets the "What to reply"
menu. The comments of such an issue are read at most once an hour.

Labels come from the issue list payload the cycle already fetched, with no
per-issue GETs (except the comment read below for a stalled 010 issue), and
are written only when the planned set differs from the current one. While an open PR covers the issue (040), `stage/stalled` belongs
to the PR and is not written on the issue; for the issue's *own* stages
(010–030) the dwell is still measured from stage entry, because the list
payload carries no comment count or activity timestamp the hive did not
bump itself (`updated_at` moves on every hive write, #12491) — the PR
engine's no-activity clock and `stalled.require_quiet` below do not apply
to issues. When the issue falls back between its own stages (a claim or
kick lapsed with no PR: 020 → 010, 030 → 010 or 030 → 020, all drawn in
the diagram so the transition monitor does not count them as anomalies) it
gets one explanatory comment and a history hop in the store. Falls out of
040 (covering PR closed: 040 → 010/030/020, also drawn) record the hop but
are not commented on the issue — the covering PR narrates its own close. The claim
relay (`hive-open-issue claim`) writes `hive/claimed-by-<who>` itself and
submits a *fact* to the stage engine (`stageengine.FactSink`, ADR-0025) —
`Claimed` / `InProgress` — which re-reads the issue and writes
`stage/020-claimed` so the label is right as soon as the claim lands; a
`hive-open-pr --issues` request (or a start comment naming a branch / PR)
is the PR evidence that re-records the claim with `pr_started=true`, which
derives `stage/030-pr-in-progress`; the PR opening submits `CoveredBy`, and
the engine swaps 020/030 for 040. Claim release, the PR-claim sync
(a closed or merged PR: `Uncovered`), parking on a decision (`Parked`) and
`/hive approve` / `/hive decision` (`Unparked`) are facts too. An agent
comment that *escalates* (opens with
`needs-decision`/`needs-direction`/…, "parking this", "Triage (x): not a …
defect") or a label request carrying only escalation labels is not a start
signal: it records no agent claim and never stages the issue 030. No code
outside the engine writes a `stage/*` label (a label request naming one is
turned into the matching fact): every out-of-cycle fact goes through a fresh
read so the derivation sees the labels GitHub has now and the mutation journal
keys the write to the item's `updated_at` — a label a human removed is
re-applied, not replayed as "already applied"; close-on-merge strips every
hive-owned label from an issue it closes. Timing shares the PR engine's state file
(`/data/stage-labels.json`, issues and PRs share a number space per repo);
an issue's record never holds a PR stage, so a PR falling `100 → 060` does
not read as the issue regressing.

> **Implemented (ADR-0025): central stage engine.**
> [ADR-0025](../adr/0025-central-stage-engine.md) puts one `pkg/stageengine`
> reconciler and a single `StageWriter` behind the two derivation paths on
> this page (issue sweep and automerge lanes) and every out-of-cycle stage
> write — the claim relay, in-progress sweep, PR-claim sync and dashboard
> submit *facts* instead of labels
> ([#13009](https://github.com/hivecommons/hive/issues/13009)); the
> per-kind rules above are the engine's derivers. The reconciler is built once per process
> (`cmd/hive/stage_engine.go`) and shared by both sweeps. Rollout is gated
> by `governor.labels.stage.engine.mode` (Settings → Labels → *Central
> stage engine mode*; takes effect on the next sweep, no restart):
>
> | mode | who derives | who writes | counted |
> |---|---|---|---|
> | `enforce` (default) | engine | engine's derivation | `stage_transition_anomaly_total{kind,from,to}` for out-of-order moves |
> | `shadow` | engine | nobody (pause; labels stay as found) | `stage_derivations_total{kind,stage}` only |
>
> Mode and the derivation / anomaly / healed counts are on
> `/api/status.stageEngine` and `/metrics`;
> the operator notes are in
> [operator-reference.md](../operator-reference.md#central-stage-engine-rollout)
> and the plan in [stage-engine-plan.md](../stage-engine-plan.md).

### Before any stage: `000-new` in the activity monitor

A freshly opened issue or pull request carries no `stage/*` label and no
stage record until the stage-label pass of the next enumeration cycle
looks at it (and, for a human contributor's issue, until a maintainer
adds a reporter-trust label — `triage/accepted` by default,
`issues.filter.reporter_trust.untrusted_require_labels`). That gap is not a
label: nothing is written on GitHub for it. It *is* a state the dashboard
shows ([#15094](https://github.com/hivecommons/hive/issues/15094)): the
`opened` webhook re-read inserts the item into the activity monitor at once,
and until something places it the row reads `000-new` in the **Open** column
with a caption naming the next mover — a maintainer (the triage gate is the
next hop; the caption says which label to add) or the hive (the stage-label
pass marks it `010-actionable`, then the scanner claims it, `020`) — and the
next-pass countdown. The gates ahead are always the same three,
in order: **triage** (reporter gate, skipped for admitted reporters and the
hive's own filings) → **actionable** (`010`, written by the stage-label pass)
→ **claimed** (`020`, the scanner). `triage/accepted` plus `help wanted` on
a human-filed issue is actionable work at every level: once the label lands
the next pass writes `010` and the scanner may claim it. An issue the hive
marked likely done (`hive/likely-done` without `hive/verified-open`) never
reads `000-new`: the stage engine leaves it without a stage on purpose
while its merged pull request awaits a person's confirmation, and its row
says that instead ([#26579](https://github.com/hivecommons/hive/issues/26579)).
The dashboard
legend is in [dashboard-sections.md](../dashboard-sections/activity-monitor.md#hive-activity-monitor).

`000-new` lasts one pass for an ordinary pull request, not several: when no
lane has an opinion about a PR that has never been staged (the hive's own
adoption and supersede PRs get `app-authored` from both the trusted-author
and the contributor lane, which is a hand-off, not an opinion), the pass
places it on the ladder's entry rung, `050-review-pending`, from the facts it
already holds — open, no `stage/*` label, no store record, no hold, not a
draft, and no lane sat the head out this pass (a mergeable state still
unknown, or a merge to the destination in flight, says nothing about the PR,
so the rung waits for a pass that actually looked)
(`stageengine.entryRungPRDecision`). When any of those refuse, `000-new`
lasts until one of them changes — a held or draft PR keeps its stage-0 row
for as long as it is held or a draft. The rung is a weak opinion: any lane's
real opinion on a later pass replaces it. A PR the store remembers is never
re-placed, so a pass that lost its lane opinions cannot churn it, and a held
PR is never forced into a stage — the hold is why it is not staged, and the
row says so. Before [#25848](https://github.com/hivecommons/hive/issues/25848)
a PR no lane judged was skipped outright and sat at stage 0 indefinitely.

### How a PR's stage is decided

The automerge sweep already computes one reason per PR per lane each cycle
(self-authored, trusted-author, contributor lane — see
[hive-merge.md](../hive-merge.md)). `automerge_stage_labels.go` maps that reason,
the review-swarm verdict for the head, and the author tier the lane actually
used to admit the PR:

| Lane reason (examples) | Stage |
|---|---|
| merged / `closed` / `gone` | terminal: every hive-owned label removed, timing forgotten |
| `draft` | no stage (stale stage removed). In either workflow, a contributor's draft that nothing moved for the adoption wait reads `072` with reason `draft-idle` and is adopted in the same pass when draft takeover is enabled. It requires `hub.pr_wait_own_draft_idle` to be on and, in detailed mode, `contribute.hive_authored_rework` to be enabled ([#27329](https://github.com/hivecommons/hive/issues/27329)) |
| `contributor-lane:no-verdict`, `review-gate:no-review-bundle`, `review-gate:awaiting-review-approval`, CI pending with no verdict | `050-review-pending` |
| CI pending, verdict approve | `060-reviewed` |
| CI green, verdict approve, no modifier, yet the lane stopped on a reason no stage claims or tripped on a transient error (`review-state-check`, `linked-issue-check`, a failed native merge-queue read `native-merge-queue-read` when the last good queue read did not park the head on the queue's answer, …) | `080-awaiting-merge-admission` (weak opinion: any lane's definite stage wins) |
| a posted reviewer decision question (`decision_requested`) on a head that conflicts with its base (`conflicting`, `not-mergeable`, or prow's `needs-rebase` label — whichever layer spelled it: the lane's own reason, the reason a route left behind, or the label alone) | the rework stage: `070-fixing` (self-authored lane or `author/hive`) / `071-needs-author` (`author/human`) / `072-returned-to-contributor` (`author/clanker`) — see [Stage 07x by author kind](#stage-07x-by-author-kind). A conflicting PR cannot merge whatever the person decides, so the conflict outranks the park and the rebase is owed now; the question stays open beside it and still gates the merge through the lanes' review-verdict gate, the same-head preserve of 085 releases the same way, and a clean head re-parks at `085-needs-decision` when its own verdict asks again ([#26482](https://github.com/hivecommons/hive/issues/26482)) |
| a posted reviewer decision question (`decision_requested`) on a changes-requested or red-CI head | `085-needs-decision`, reason `contributor-lane:decision-requested` — no fixer is kicked for such a head, and red CI or a change request is moot if the answer is to close it ([#14607](https://github.com/hivecommons/hive/issues/14607)) |
| a trusted maintainer answered that question on the same head — `/hive decision <instruction>` or a CHANGES_REQUESTED review (recorded in `review-human-change-requests.json`, head-scoped) | `070-fixing`, reason `contributor-lane:decision-answered`: the answer is folded into the reviewer verdict for that head on every tick and after a restart, so the stage never re-derives 085 from the stale `requires_human` verdict. A bare `/hive decision approve` instead answers that `requires_human` question; it does not remove a `hold` label or provide the broad GitHub-review override for `changes_requested`/`reject`. A new head draws a new verdict with no answer and asks again ([#14679](https://github.com/hivecommons/hive/issues/14679)) |
| CI red (`check-failing:*`, `required-check-failing:*`, `status-*`), `conflicting`, `not-mergeable`, `changes-requested`, verdict changes_requested/reject, `needs-rebase` present, `closing-contradiction:#N` (the PR body closes #N and also says #N stays open or is partial — a `Refs #N` line saying partial, remaining, deferred, follow-up or not (yet) addressed, "#N stays open", or a close the body names only as a condition or a rejected option ("to choose option A …, close #N", "Option A: close #N", "if …, this would close #N"), which hive reads as no claim yet GitHub closes on all the same, [#29126](https://github.com/hivecommons/hive/issues/29126); every lane refuses it right after its label checks, before admission, CI or soak, and a body edit releases it, [#15025](https://github.com/hivecommons/hive/issues/15025)), `closing-contradiction-commit:#N` (a commit message on a merge-ready head closes #N and the PR body says #N stays open or is partial, by the same wording; read with the linked-issue gate; a reworded commit message or a body edit releases it, [#26452](https://github.com/hivecommons/hive/issues/26452)), `closing-keyword-targets-pr:#N` (a closing keyword in the PR body, or in a commit message on a merge-ready head, names open pull request #N, which GitHub would close on merge; a closed pull request is left alone, since closing it again is a no-op; read with the linked-issue gate, [#15025](https://github.com/hivecommons/hive/issues/15025)). None of the three applies to a PR whose base is not the repository's default branch (a forward-merge, say): GitHub acts on closing keywords only there, so such a PR closes nothing | `070-fixing` (self-authored lane or `author/hive`) / `071-needs-author` (`author/human`) / `072-returned-to-contributor` (`author/clanker`) — see [Stage 07x by author kind](#stage-07x-by-author-kind). A head whose App-linked commits carry a `Signed-off-by` the squash would misattribute to the PR author (`hive-signoff-attribution`) follows the same split: the branch owner is the only one who can rewrite them. One exception, the same shape as `merge-refused:review-required` below: a head the workflow-path fence holds for an owner's approval with the owner-approval release on (`contributor-lane:workflow-path`) and whose every red check (beyond a fork guard or a held one) is one the base's read, non-empty required set does not hold never takes this row — it stays at `085-needs-decision` under the fence's ask with the red check named in the entry comment's head digest ([#29149](https://github.com/hivecommons/hive/issues/29149)). |
| `re-review-requested:<login>[,<login>…]`: a change request is standing on the PR (that login's latest Approve / Request changes / Dismiss review is Request changes), and every one standing is on an older commit with content pushed since — not on the head, and not carried to it by a merge of the base (the walk an approval uses, `automerge_review_head_binding.go`). GitHub keeps such a review blocking until its reviewer re-reviews or it is dismissed, so the PR waits on the reviewer, not on the author who pushed the fix. A request on the head (or one with no commit) is still `contributor-lane:changes-requested` / `changes-requested` above. The contributor lane and the trusted-author lane return it, and so does every lane's merge-gate refusal (the self-authored, trusted-author, contributor, queued and native-queue merges); when the reviews cannot be read to tell, the refusal reports `changes-requested-gate-unreadable` instead ([#25579](https://github.com/hivecommons/hive/issues/25579), [#26470](https://github.com/hivecommons/hive/issues/26470)). The shared rework lane does not offer such a head, nor a `human-changes-requested` row whose reason was read on a commit the PR has since replaced | human hand-off, **decision** cause → routed by the head's evidence like the lane rules below: red CI, a swarm `changes_requested` or a conflict on the new head is still the author's (070 / 071 / 072), a head with no verdict yet is `050`, otherwise `085-needs-decision`. Never 071 / 072 for the old review, so the author is not nudged, no adoption clock runs, and the Activity monitor asks the reviewer ("@reviewer requested changes on an older commit; @author pushed `<sha>` since. Re-review it, or dismiss the review?", wait kind `re-review-requested`, who the reviewer) instead of calling the author offline. The 085 note names each review, its commit and a compare link to the push since. The hive never dismisses the review itself (projectbluefin/chairlift#799) |
| `contributor-lane:soaking(...)` | `095-pre-merge-soak` |
| `head-changed-since-eval`, `merge-failed`, `merge-queue-required` (the base branch's ruleset only accepts merges through GitHub's merge queue and the transport is a static token that cannot enqueue, so the direct REST merge is refused; with App auth on a repo opted in through `auto_merge.native_merge_queue` these bases are enqueued instead, see [native-merge-queue.md](../native-merge-queue.md); logged as a skip rather than a merge error, [#14018](https://github.com/hivecommons/hive/issues/14018); the self-authored sweep then skips the direct merge on that base for 30 minutes and logs the skip once per PR head, [#14068](https://github.com/hivecommons/hive/issues/14068); the trusted-author, queued and contributor-lane sweeps skip it the same way, sharing one memory of such bases; while a base is remembered the dashboard shows its otherwise-green PRs as a person's to merge, not Merge-eligible; with `auto_merge.require_current_base` on, a head behind such a base is not updated for 24 hours after the last refusal and holds here instead, so the base moving does not reset its review), `required-checks-expected`, `behind`, `updated-branch`, `behind-update-budget-exhausted` (a behind PR a sweep lane did not update only because the lane's branch-update budget for that repository and sweep, `auto_merge.branch_updates.max_per_repo_per_sweep` (default 5), was spent; retried next sweep, waits on the hive, [#12607](https://github.com/hivecommons/hive/issues/12607). The budget is counted per repository and applies to the self-authored, trusted-author and contributor lanes' behind updates, [#26219](https://github.com/hivecommons/hive/issues/26219) (the merge train's update of a front-merged sibling on a base that does not require up-to-date branches is the train's own overlap repair and is not counted). On a base branch that requires up-to-date branches, with `auto_merge.branch_updates.merge_ready_only_on_strict_base` on (the default), a behind PR that is approved and green does not wait here: it waits at CI / Review as `base-refresh:queued-behind#N`, which names the PR whose refresh it is behind, and a behind PR that is not yet approved and green keeps its own review or CI reason and is not updated; the reason is answered as soon as GitHub reports the head behind and the budget spent, before CI and the review gate are read, so the head's own facts decide the stage — a standing change request or a complete changes-requested review bundle goes to the author's rework stage, a red check on a head that is not the hive's own to fixing under `optional-check-failing:<check>`, and a configured review that has not approved the head to `050-review-pending`; only a head none of these facts hold stays here, [#26262](https://github.com/hivecommons/hive/issues/26262)), `release-hold*`, `native-merge-queued: queued (position N, STATE)` (the PR was enqueued into GitHub's native merge queue), `native-merge-queued: already queued (position N, STATE)` (the contributor lane found the PR in that queue at its head while GitHub reported its mergeability unknown, whoever queued it, for example a maintainer by hand; see [native-merge-queue.md](../native-merge-queue.md)) and the failures `native-merge-queue-read` (reported with its error, so it is the tripped-lane row above, never an 085 park; when the last good queue read, under an hour old, reported the queue's method refusal or the merge queue's rejection of the same head, a failed read reports that remembered reason instead of the read failure, see [native-merge-queue.md](../native-merge-queue.md)), `native-merge-queue-enqueue` (while a failed enqueue waits out its backoff the reason carries GitHub's error text, `native-merge-queue-enqueue: last try failed (<error>), next try 4m after it`; see [native-merge-queue.md](../native-merge-queue.md#enqueues-github-does-not-accept)), `native-merge-queue-method`, `native-merge-queue-rejected` (the merge queue removed the hive's own entry for this head without merging it; a head that is not behind is retried after 30 minutes, once per base tip; see [native-merge-queue.md](../native-merge-queue.md#current-base-gate)) | `100-merge-queue` (unless a parking or refusal rule below applies, or the reason is `behind-update-budget-exhausted` and the head's own facts say it is not ready — see that reason above) |
| CI red (required or optional check) while the PR is deferred to an open `[shared-ci]` incident for the same head — through the `<!-- hive-shared-ci-<n> -->` marker a fix lane stamped, the governor's `deferred_incident`, or with no marker at all by being listed on an open tracker the hive's own shared-CI issue sweep filed, when every check failing on the head is a check that tracker tracks ([#27772](https://github.com/hivecommons/hive/issues/27772)) | `050-review-pending` / `060-reviewed`, reason `shared-ci-incident:<n>`: the base or a shared check is what is red, so the PR is never sent to 070/071/072, never nudged and never stalled. A 072 nudge already posted for the head (the nudge goes out on entering 072, and the incident marker can land minutes later) is edited in place to say it was withdrawn, and the head's nudge count is reset. Once the incident closes the PR stays deferred until the shared-CI rerun sweep has re-run its failed jobs, or on a hive-authored PR whose incident closed through a merged build-file fix merged the base in (at most 30 minutes); a head still red after that is handed back as usual, with a fresh nudge. Conflicts and requested changes stay author-facing ([#12606](https://github.com/hivecommons/hive/issues/12606)) |
| CI red (required or optional) while **every** failing check on the head is also red on the base branch's tip — the governor's `base_red_checks` / `base_red`, set during CI enrichment when a same-named latest check run on the base ref (meta checks excluded) concluded failure / timed_out / cancelled / action_required / startup_failure / stale **and** the PR's changed files include none of `.github/workflows/*`, `Dockerfile` / `Dockerfile.*` / `*.Dockerfile`, `go.mod` / `go.sum` (a PR touching those plausibly owns the check and stays author-facing; a diff beyond the file-list page budget also stays author-facing). A failing check that only reports failed shards (its one error starts with `Failing shard(s):`, like hive's own `coverage` job, which a push to the base skips) counts as red on the base once every other failing check is. The governor remembers each base's red checks across passes: a check stays red on the base until a read sees the tip's run of it complete green, so a tip whose run is still queued or in progress, or a base listing that fails (logged at Warn), keeps the base's last red set; a check not seen red for 2 h is dropped. A new head the CI enrichment has not read yet is classified from that memory at the stage pass: every check red on the head (its check digest) is remembered red on the base and the head touches no CI-owning path (an unreadable file list stays author-facing). The memory lives in the process and is first published when the first CI enrichment after a start finishes; until then the stage pass reads the base tip itself, at most once per base every 10 minutes (a failed read is retried after a minute), and a head whose every red check is red there is base red the same way. That read is the head digest's own (commit statuses as well as check runs, latest run per name and app, ignorable checks skipped), not the enrichment's check-runs-only read; a check still running on the tip, or with no run there, is not red, and an unreadable tip stays author-facing. Because that read can miss the base's red, an automatic adoption also waits until the memory is published (logged once per head as `adoption deferred until the base-red memory is published`); an operator's Adopt now or `adoption/supersede` request does not wait. Before this, every base read as not red for that window, and a PR already past its 072 grace was adopted for the base's red ([projectbluefin/common#1689](https://github.com/projectbluefin/common/pull/1689), 2026-11-18) | `050-review-pending` / `060-reviewed`, reason `base-branch-red:<check>,<check>` ("waiting for the base branch's CI to recover (…) — not this PR's fault"): never 070/071/072, never nudged (a 072 nudge already posted for the head is edited in place to say it was withdrawn), never stalled, still not merged (the lane's skip reason is the same token). The fix loop counts no attempt, kicks no fixer, and posts one `<!-- hive-base-branch-red -->` hold comment per head; an escalation the hive itself raised (ledger `label_applied`) over such a head has its `needs-human` removed with the hold wording. The next evaluation after the base goes green re-evaluates the head: a still-red PR is handed back as usual. Conflicts and requested changes stay author-facing (seen on [#13270](https://github.com/hivecommons/hive/pull/13270) and [#13258](https://github.com/hivecommons/hive/pull/13258), 2026-10-20) |
| CI red (`required-check-failing:*`, `check-failing:*`) on an approved, otherwise-ready head — the reviewer approved this head, no person asked for changes on it, no hold, park or standing decision — whose every red Actions run on the head GitHub concluded `cancelled` or `stale`: nobody failed, the runner was cut off or the run never finished reporting, so there is nothing for a fixer to fix (hivecommons/forager#145 sat hours on a cancelled `Accessibility gate (WebKitGTK)` job) | `050-review-pending` / `060-reviewed`, reason `check-cancelled:rerun`: the hub re-runs the affected workflows through the Actions API (caller `hive:cancelled_check_rerun`, at most once per head, a `ci_rerun` write-back) and the PR waits in review instead of going to 070/071/072. A `failure`/`timed_out` run is never re-run — that head is the author's as usual, the long-standing exception being a run whose failure is a pure git-transport fault, and since [#26198](https://github.com/hivecommons/hive/issues/26198) one whose failed job ended on a GitHub API rate-limit refusal (`API rate limit exceeded for installation`, a secondary rate limit, or a workflow script's `Rate limited:` failure), both of which the re-run paths answer as infrastructure — and neither is a human-held or human-parked PR; a `stale` run counts as red on this cause only, so the runner-shutdown re-run above keeps its cancelled-only reading |
| CI red (required or optional) on a **fork** PR while **every** failing check's annotation says the check refuses forks (case-insensitive `fork pull request(s) cannot`, `maintainer must push this branch`, or `cannot publish` together with `fork` — a fork-publication / fork-secrets guard) | `085-needs-decision`, reason `fork-guard:<check>,<check>`: never 070/071/072, never nudged, never adopted (074) — neither the author nor the hive can turn the check green by pushing to the fork. The entry comment names the check and says a maintainer must push the branch to the repository (or run or approve it for head `<sha>` as the repository requires). A new head on the same fork PR (a merge of the base, or the author's push) keeps the guard while the lane's red check is one of the recorded `fork-guard:` checks, so the PR does not drop to 072 and nobody is nudged before the annotation for that head is read. A fork PR head that nothing has classified yet (its first red head, or a PR that came to 072 for another reason first) is classified from its own check annotations with the same rule, once per head and set of red checks, before it can be nudged: a head red only on fork-guarded checks goes straight to 085 and the guard is recorded for later heads (projectbluefin/utah-packages#972, where the author was nudged and sent relay rework for a fork-gated Canary five minutes before the annotation was read). That holds when the lane stopped at a gate or fence before its CI step too (`contributor-lane:sentinel-blocked`, `contributor-lane:workflow-path`): whether the head is red then comes from its own check digest, the 085 reason is still `fork-guard:<checks>` (unless a reviewer's `requires_human` question is owed on the head too: the verdict's reason is kept then, and the note lists both), and the entry comment names the guard and keeps the gate or fence beside it (a sentinel alert, a hold, the workflow-path rule). A pass that cannot read the head's checks keeps a PR parked on the guard where it is, rather than dropping it to 050/060 for the ten minutes the failed read is cached. Before, such a head's annotations were never read and the red guard sent the PR to 072 with a nudge (projectbluefin/utah-packages#1258 and #1263). The hive also does not update the branch of a fork head that waits on a fork-guarded check: the run a maintainer dispatches proves one exact head, and a merge of the base would discard it. That includes the stale-red base refresh, which used to read the guard (green on the base, which is not a fork) as fixed by the base and merged it in (projectbluefin/utah-packages#1258). One exception, in the stale-red base refresh only: when GitHub's merge queue made the PR's last removal from the queue, over failed checks, the refresh merges the base into a head that is behind it before a maintainer spends a run on it, unless a `workflow_dispatch` run on that head has passed or is still going, or the PR carries a sentinel alert ([sweeps-and-operations.md](../operator-reference/sweeps-and-operations.md#stale-red-base-refresh-stale_red_base_refresh), projectbluefin/utah-packages#1611). Once the check is green the guard drops and updates resume before merge. While the PR stays parked across new heads, the entry comment is rewritten in place for each one, so it always names the current head, and it says that a run which passed on an earlier head does not cover this one even when the patch is the same, because a rebase or a merge of the base changes the code the check runs (projectbluefin/utah-packages#917). The dashboard's 085 question asks a maintainer to act on the guarded check as its own message asks (run or admit it for this head, or push the branch to the repository), or close the PR. *Let hive decide* reads the same guard, from the park reason, the stage record or the enumeration's copy of the head, so it also sees it on a fork PR parked for another reason (an adoption that stalled on the fork) whose only red checks are guarded. It never asks the author or the hive's fixer to make CI green there: with nothing else owed it recommends the maintainer's step and keeps the park (rule `fork-guard-maintainer`). With a conflict, a missing sign-off, a review finding or another red check owed too, those go to their owner as usual (an offline contributor's PR is still adopted, as the adoption engine adopts it) and the decision names the guarded check as the maintainer's step after them. A PR another person's or the hive's PR already covers is still closed as a duplicate, and a reviewer's question on a person's PR is still the maintainer's decision. A same-repo PR with the same message, or a fork PR with any other red check, is handed back as usual ([#14273](https://github.com/hivecommons/hive/issues/14273), projectbluefin/utah-packages#862 and #869) |
| GitHub holds workflow runs on the head behind its approve-workflows gate (`action_required`), and the hive's approval sweep decided it will not approve them: its trust policy does not cover the head (an untrusted author or a fork head), `governor.ci.auto_approve_workflows` is off, or GitHub refused the approval (no `actions: write`). Whatever the lane said next (`contributor-lane:author-association`, `contributor-lane:no-linked-issue`, `contributor-lane:no-verdict`, a lane error) | `085-needs-decision`, reason `workflow-approval-required:held-runs:<run id>,<run id>`: no required check can report until a maintainer clicks **Approve and run** (or approves the head on the dashboard, which the sweep honours), so this wins over the lane's own reason. A trusted head the sweep has not decided on yet is not parked. Closed, merged, draft, held and sentinel-flagged PRs keep their own stage, and a lane that already reports `workflow-approval-required:<ctx>` (after posting `/ok-to-test`) or `unauthorized:<step>` keeps its own, more specific reason. The reason clears on the next enumeration after the runs start or the head changes. The missing-check base refresh never updates such a PR: a new head's runs would be held again (projectbluefin/server#686). |
| a **non-required** check on the current head is red | A `contributor-lane:soaking(...)` reason keeps `095-pre-merge-soak`; a merge-queue reason (for example, `native-merge-queued` or `release-hold*`) keeps `100-merge-queue`. The check stays visible in the rollup but does not return the PR to its author or trigger a contributor fix task ([#24214](https://github.com/hivecommons/hive/issues/24214)) — except on a head the lane answered `behind-update-budget-exhausted`, where a red check on a head that is not the hive's own does return the PR to its author under `optional-check-failing:<check>`, because that reason is answered before the gates ran and the head's own facts decide ([#26262](https://github.com/hivecommons/hive/issues/26262)). Existing precedence is unchanged: human parking and merge refusals (such as `merge-refused:required-check-failing:<check>` or `native-merge-queue-method`), fork guards, shared or base-branch CI failures, and red required checks are still handled before soak or queue. On an unadmitted head, the optional failure can still be named in `optional-check-failing:<check>` at 071/072; the hive's own PR is exempt ([#23223](https://github.com/hivecommons/hive/issues/23223)). Another bot's PR that only a person merges can park at `085-needs-decision` with `bot-author:optional-red:<check>` (see the stage-pass rows below). |
| `label:hold`, `label:blocked`, `held`, `sentinel`, `contributor-lane:sentinel-blocked` | A gate stops the merge. The head's evidence determines earlier stages: pending CI stays in review and conflicts or failing checks return to the author. A hold-class label prevents an otherwise clean head from reaching 090; it parks at `085-needs-decision` until the hold is lifted. Sentinel and `blocked` remain gates on the progress stage. A fork PR whose red checks are fork guards goes to 085 with reason `fork-guard:<checks>`. A held head reported `dirty` goes back to its author (070 / 071 / 072); an unknown or older-head mergeability state is not a conflict. |
| `label:needs-human`, `exempt-label`, `excluded-label:*`, `human-merge-path*`, `intent-*`, `contributor-lane:workflow-path` / `tests-removed` / `no-reviewer` / `review-off` (a verdict is required but the review swarm is off, so none will be requested) / `reporter-trust-hold`, `pr-head-out-of-sync` (GitHub has shown an older commit than the branch's tip as the PR's head for 10 minutes and refuses update-branch; a person closes and reopens the PR or pushes a commit), `workflow-permission` (GitHub refused update-branch or the merge-forward with a 403 because the base changed `.github/workflows/` and the token the hive used lacks the workflows permission; no token the hive holds can push that update, so it is not sent to 070), `fork-workflow-update` (the same update-branch refusal on a fork head: the App is not installed on the fork, so no grant lets it push there; this row is a person's PR and every agent's head except one that is approved, all green and owes nothing else, which goes to `072-returned-to-contributor` like `fork-not-editable` because its relay can push to its own fork branch, and comes back to this row after the 072 dwell spent there if the head never moves), `linked-issue:hold:#N:<label>` / `linked-issue:needs-decision:#N:<label>` (an open issue the PR closes is held or parked — see [Holding an issue](glossary-and-operations.md#holding-an-issue); under `decisions.one_rule` `enforce` a `needs-decision` one waits at `050` / `060` instead of `085`, see [the rule](../one-decision-rule.md#parks-lifted-at-their-source)) | human hand-off, **decision** cause → routed by the head's evidence (below); lands at `085-needs-decision` when the head is otherwise clean; a head a reviewer asked changes of goes to its fixing stage first ([#29211](https://github.com/hivecommons/hive/issues/29211)). `contributor-lane:workflow-path` reads "awaiting owner approval": a trusted merger's `APPROVED` review on the current head (or a dashboard `/hive decision approve`) releases the fence and the lane merges the PR itself (`owner_approval_releases_workflow_fence`, [#14664](https://github.com/hivecommons/hive/issues/14664)); only with the toggle off, or when the App lacks `workflows: write` for the merge (`hive:unauthorized`, `merge-workflow-path`), does an approved head park at `090-ready-for-human-merge` for a person's click. With the release on, a red check on the head does not send it to 070/071/072 when every red check (beyond a fork guard or a held one) is one the base's required set does not hold and that set was read and is not empty (a base that requires no check by name has no optional one, [#29211](https://github.com/hivecommons/hive/issues/29211)): the ask is the owner's to weigh — a check the base does not require often cannot pass before the merge at all (Danathar/arch-bootc#923) — so the head stays at `085-needs-decision` under this reason and the entry comment's head digest names the red check (`2/3 checks green, red: e2e`) instead of hiding the ask behind a repair stage ([#29149](https://github.com/hivecommons/hive/issues/29149)). A red check the required set holds, or a set that could not be read, still sends the head to its author with `check-failing:<check>` as usual. A head that also touches `auto_merge.human_merge_paths` (and that the pin-only exception cannot admit) is never asked for that approval, because the human-merge-path rule refuses the merge after it: no decision is owed, so it routes to `090-ready-for-human-merge` under the human-merge-path reason once it is reviewed, green and soaked; a PR wearing the hive's own human-merge-path `hold` stays at 085 until the hold is lifted |
| `merge-refused:review-required` (GitHub answered the merge with 405 "At least N approving review(s) is/are required by reviewers with write access"; on a base with a native merge queue it is GitHub refusing the enqueue with an `UNPROCESSABLE` error while its `reviewDecision` for the PR reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED`, whatever words the refusal uses: the hive asks once per commit, does not enqueue that commit again while `reviewDecision` stays the same (it re-arms like the direct merge, after 30 minutes included), and enqueues on the first pass after the approval, see [native-merge-queue.md](../native-merge-queue.md#enqueues-github-does-not-accept)), `merge-refused:method-not-allowed` (405 "Merge commits / Squash merges / Rebase merges are not allowed on this repository") | human hand-off, **decision** cause, as above: lands at `085-needs-decision` when the head is otherwise clean, and the entry comment names the rule GitHub refused the merge on. A red check on the head does not outrank the refusal. A lane sends the merge (or the enqueue) only after its own CI gate passed on that head, and that gate stops on a red required check, so a check that is still red is one the lane does not gate on: it merges past it as soon as the person has done their part. The PR therefore stays at `085-needs-decision` under this reason instead of going to 070/071/072 with `check-failing:<check>`, which hid the request for the person's step behind a repair stage, and the entry comment's head digest still names the red check (`2/3 checks green, red: e2e`) so the person asked to act sees it. This holds on every lane and for every red check on the head, whether it is the pull request's own, red on the base branch too, or covered by a shared-CI incident. A red fork-guard check beside the refusal keeps its own `fork-guard:<checks>` ask, since the maintainer approving the merge is the person who can run it. The same holds for `native-merge-queue-method` (the hive elected a merge commit to keep a PR's mixed authorship and the queue's merge method is not `MERGE`, so the hive does not enqueue it; see [native-merge-queue.md](../native-merge-queue.md)). A merge conflict, a missing DCO sign-off, a `changes_requested` verdict or a person's change request on the head still sends the PR back to its author first (the evidence table below). One limit: the lane's gate is only as exact as the required set it read. Where the hive could not read the base's required checks, or gated on the configured `auto_merge.required_checks` list in their place, a check GitHub requires may be red past the gate, and GitHub's refusal may then still be named `merge-refused:review-required`: on the merge-queue path any `UNPROCESSABLE` refusal while `reviewDecision` reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED` is, and on the direct path the review wording can match a 405 that also names a failing check. The comment still names the red check in its head digest, and GitHub keeps refusing the merge for it after the approval. Every sweep (self-authored, trusted-author, queued, contributor lane) logs these as skips, not `merge-failed` errors, and stops calling merge: a review refusal is remembered per PR head and re-armed when the head moves, when GitHub's `mergeable_state` for the PR changes (an approving review turns `blocked` into `clean`), or after 30 minutes; a method refusal is remembered per repository and method for 30 minutes. The hive never switches the merge method on its own (a forward merge or a `merge-method/merge` PR must not be squashed), so `method-not-allowed` is a manual-merge park. Any other 405, 409 or 422 is still `merge-failed` When a person's change request still stands on the PR (their latest review is `CHANGES_REQUESTED`, on any head, and it was neither dismissed nor followed by their approval), the `review-required` comment does not ask for an approval over it. It names each reviewer, the commit they reviewed and a compare link to what the hive pushed since, and asks them to re-review, or a maintainer to dismiss the review. GitHub keeps such a review standing across pushes ([projectbluefin/utah-packages#633](https://github.com/projectbluefin/utah-packages/pull/633)). A 405 "Pull Request has merge conflicts" is reported as `conflicting` (070), not `merge-failed`, and the self-authored sweep re-reads `mergeable_state` right before the merge call and skips a head GitHub now calls `dirty`, so it does not call merge on a conflicting PR. |
| `native-merge-queue-rejected-repeatedly` (GitHub's merge queue removed the hive's own entry for the same head with `failed_checks` more than once on the same base tip, so its 30-minute retry is spent; see [native-merge-queue.md](../native-merge-queue.md#current-base-gate)) | human hand-off, **decision** cause: `085-needs-decision`, and the entry comment links the repository's merge-group runs. The hive retries the same head on its own 2 hours after the second failure and then every 6 hours; a retry that passes merges, one that fails returns here on the next pass. The row's **Retry now (the cause is fixed)**, or a `/hive decision approve` comment, after the failure re-queues it on the next pass (a plain approving review on GitHub does not); Give direction and Let hive decide are off on that row. A new head retries at once; a base that moves past the head takes the update-branch path where the lane has one. Under [`decisions.one_rule`](../one-decision-rule.md#parks-lifted-at-their-source) `enforce` the head is not parked: it takes the fixing stage (`070`, or `072` for a contributor) with the same reason, and the retries are unchanged. |
| `merge-refused:required-check-failing:<check>` (GitHub refused the native merge-queue enqueue in words that name a required check failing on the head, `Pull request has failing required statuses` or `Required status check "<check>" is failing`, although the hive's own CI gate had passed the head; the bare `merge-refused:required-check-failing` when GitHub named no check; see [native-merge-queue.md](../native-merge-queue.md#enqueues-github-does-not-accept)) | human hand-off, **decision** cause: `085-needs-decision`, not `100-merge-queue`. The hive's GitHub App cannot re-run a check, so the entry comment names the check, links the PR's checks and asks a person to re-run it or push a fix. The hive does not enqueue that commit again until the commit changes, GitHub's `mergeable_state` or `reviewDecision` for the PR changes, the hive's own CI read of the commit shows that check itself red or running (it failed there too, or a re-run started; another check that is not green does not count, and a refusal that names no check waits for the other triggers), or 30 minutes have passed. The dashboard's 085 question says the same and leaves Approve off, since approving does not re-run the check. Before, the refusal had no name: it backed off at `100-merge-queue` for up to an hour at a time, and the Overview card read "merges on its own" while nothing would clear it without a person (a fork PR whose required check failed was retried hourly for 13 hours). |
| `unresolved-review-threads` (GitHub refused the merge, or the native merge-queue enqueue, with "All comments must be resolved" or "A conversation must be resolved before this pull request can be merged.": the base requires conversation resolution and at least one open thread is not one the hive resolves itself — a person's or another bot's thread, a hive thread someone has replied in (the pull request author's own reply stops counting once the commented lines change or the hive's review approves a newer head after it), or a hive finding not marked non-blocking, outdated or not — or GitHub refused three times on the head with nothing visible to resolve; with `review.severity.block_at: P3` no hive finding is non-blocking, so every such refusal parks here) | human hand-off, **decision** cause, as above: lands at `085-needs-decision` when the head is otherwise clean. The entry comment names the rule and which kinds of thread the hive leaves for a person; it does not list the threads. A red check on the head does not outrank this refusal either, for the reason given for `merge-refused:review-required` above: the PR stays at `085-needs-decision` and the red check is named in the entry comment's head digest. When every open thread is the hive's own and marked non-blocking, the lane resolves them instead and reports `review-threads-resolved` (`100-merge-queue`), and the next pass merges or enqueues the same head; when nothing explains the refusal (the thread read failed, a thread was resolved meanwhile, the resolve calls failed) it reports `review-threads-pending` (`100-merge-queue`) and asks again after 5 minutes, parking here after three such refusals. See [The hive's own review threads](../review-bot-threads.md#the-hives-own-review-threads) for which merge paths do this. A park is remembered per PR head: the lane does not call GitHub again for it until the head moves or 30 minutes have passed, and after a park expires one more unexplained refusal parks it again at once (no fresh retries). `review-threads-pending` is not a ready merge-train front: the train merges the PRs behind it while it waits. The enqueue refusal used to be logged as "effect outcome uncertain, reconciliation required" and retried on every sweep (projectbluefin/gutenprint-printer-app#254, projectbluefin/ps-printer-app#221) |
| `unresolved-review-threads` (GitHub refused the merge, or the native merge-queue enqueue, with "All comments must be resolved": the base requires conversation resolution and at least one open thread is not one the hive resolves itself - a person's or another bot's thread, a hive thread someone has replied in, or a hive finding not marked non-blocking, outdated or not - or GitHub refused three times on the head with nothing visible to resolve; with `review.severity.block_at: P3` no hive finding is non-blocking, so every such refusal parks here) | human hand-off, **decision** cause, as above: lands at `085-needs-decision` when the head is otherwise clean. The entry comment names the rule and which kinds of thread the hive leaves for a person; it does not list the threads. When every open thread is the hive's own and marked non-blocking, the lane resolves them instead and reports `review-threads-resolved` (`100-merge-queue`), and the next pass merges or enqueues the same head; when nothing explains the refusal (the thread read failed, a thread was resolved meanwhile, the resolve calls failed) it reports `review-threads-pending` (`100-merge-queue`) and asks again after 5 minutes, parking here after three such refusals. See [The hive's own review threads](../review-bot-threads.md#the-hives-own-review-threads) for which merge paths do this. A park is remembered per PR head: the lane does not call GitHub again for it until the head moves or 30 minutes have passed, and after a park expires one more unexplained refusal parks it again at once (no fresh retries). `review-threads-pending` is not a ready merge-train front: the train merges the PRs behind it while it waits. The enqueue refusal used to be logged as "effect outcome uncertain, reconciliation required" and retried on every sweep (projectbluefin/gutenprint-printer-app#254, projectbluefin/ps-printer-app#221) |
| `contributor-lane:no-claim` / `claim-*` / `author-association` / `no-linked-issue`, `untrusted-author-role`, `author-permission-missing` | human hand-off, **trust** cause → routed by the head's evidence (below); lands at `090-ready-for-human-merge` when the head is otherwise clean |
| hand-offs (`not-app-authored`, `trusted-bot-lane`, `trusted-author:app-authored`, `contributor-lane:app-authored`, `trusted-author:left-to-contributor-lane` for an author with the trusted role but no write access whom the contributor lane admits by registry tier), transient fetch errors, `base-refresh:merge-guard` (the lane skipped the PR because a merge to its destination was in flight; no opinion even though the lane reports it as an error, so it never reads as 080 over a standing 085, [utah-packages#917](https://github.com/projectbluefin/utah-packages/pull/917)), `mergeable-unknown` (GitHub has not computed the merge yet, so the contributor lane stopped before admission, review or CI; no other lane's weak opinion, such as the trusted-author lane's `untrusted-author-role`, stands in for it either, so a 090, 072 or 095 never drops to 080 or 090 for the pass, [utah-packages#1222](https://github.com/projectbluefin/utah-packages/pull/1222)) | no opinion — the owning lane decides; nothing is written. An App-authored PR is handed off by the trusted-author and contributor-lane tiers under their own reason; the self-authored lane owns it, and its `review-gate:no-review-bundle` is the stage's reason while the swarm has not reviewed the head ([#14482](https://github.com/hivecommons/hive/issues/14482)) |

**The human-merge-path label is not a gate on the fixer.** A PR the human-merge-path rule labelled `needs-owner-merge` reaches the stage as `human-merge-required` (the lanes skip it as an `auto_merge.human_merge_labels` label). When the hive put the label on (the App applied it last and its human-merge-path notice is on the PR), the route reads it as `human-merge-path`, a person's merge, not as a breaking change; a label a person added keeps the breaking-change wording. Either way the PR is not held: a red head goes to the fixing stage like any other, and a trusted maintainer's *changes requested* review on the head (or on the head the App only merged the base into) makes the lane reason `human-changes-requested`, so the fixer is kicked. Only the merge waits for a person.

**Whose check run it is.** GitHub lists check runs per commit, and two PRs can share a head (a maintainer's in-repo copy of a fork PR). When a PR is evaluated, a red check run another PR produced on that head does not count against it. A run whose `pull_requests` names other PRs but not this one is dropped, and so is a run naming no PR (how GitHub reports a fork PR's runs) that ran for a different head: the Actions workflow run behind its check suite names the head repository and branch, so an in-repo copy pushed under the fork's branch name is still told apart; a suite from another app, with no workflow run, is judged on its head branch. projectbluefin/utah-packages#890 went to 072 for "Failing checks: Canary" on the fork PR #878's Canary run at the same SHA, before #890's own Canary had started. A lookup that fails keeps the run. For a check the base requires, a run of the same check, from the same app on the same commit, from a suite that ran for another branch does not outrank the PR's own run either, whatever its state: once a run is known to be the PR's (it names the PR, or its suite ran for the PR's head), the other branch's run of that check is dropped, since GitHub judges a required check on the PR's own run. A check the base does not require keeps every run, so a maintainer's run of a fork-guarded check dispatched on another branch still clears the guard. A passing run dispatched on another branch at the same commit used to hide the PR's own failed run, so the hive enqueued a head GitHub refused for that failure. With no run known to be the PR's, the other branch's run counts as before, and a suite that cannot be read keeps its run.

When several lanes see the same PR the self-authored lane outranks the
trusted-author lane, which outranks the contributor lane; the trusted-author
lane's bare `untrusted-author-role` is a weak opinion the contributor lane
refines. A weak opinion (any admission reason — "this lane cannot vouch for
the author") is only written once every lane enabled for the repository has
reported on the PR in the same reconcile pass. Two drivers run the lanes
against one process-wide tracker (the engine's own ticker and the main loop's
queued sweep), so one pass can drain a maintainer PR's trusted-author
observation and the next hold only the contributor lane's `no-claim`; an
incomplete pass is treated as no opinion rather than written as 090 and
flipped back a minute later.

The same holds for an owned opinion. The tracker remembers which lane set a
PR's stage and for which head. When that lane outranks the lane deciding now,
did not report this pass, and last reported on the same head within 30
minutes, the lower lane's different stage is not written: the self-authored
lane runs only in the engine's ticker, so a trusted-bot fork PR it put at
`070-fixing` otherwise went to `072-returned-to-contributor` on every queued
sweep and back on the next tick (projectbluefin/utah-packages#878). A new
head, a closed or merged PR, or the owning lane staying away past 30 minutes
lets the other lane's stage through.

A maintainer's own PR is therefore not a 090 case at all: with
`auto_merge.trusted_authors` on (the hive's default spoke config —
`require_role: merger`, `require_github_permission: true`), the
trusted-author lane admits an `authorized_users` owner/merger with
write/maintain/admin permission and merges the PR itself once CI is green,
no `CHANGES_REQUESTED` review is outstanding and no `hold`/`do-not-merge`/
`needs-human` label is present. Only the lane's own reasons (CI pending or
red, `conflicting`, `label:needs-rebase`) hold it at 050/072; a human
`/lgtm`+`/approve` is never required.

#### Human hand-offs: 072 / 050 / 085 / 060 / 090

A lane stops at admission or at a hold before it looks at CI, so "a human
must act" alone says nothing about whether the merge button is safe. For
every such hand-off the engine gathers what the lane skipped — the reviewer
verdict for the **current** head, a digest of the head's checks (tide and
the other merge-metadata contexts excluded) and its DCO context, the
`sentinel-alert` / `hold` / `do-not-merge*` / `needs-decision` labels, the
conflict reason and the contributor lane's soak — and
`stagelabels.RouteHuman` decides, in this order
([#12528](https://github.com/hivecommons/hive/issues/12528)):

| Evidence | Stage |
|---|---|
| verdict changes_requested at the head, any red gating check (except when the lane's reason is a merge or enqueue refused for a person's step: `merge-refused:review-required`, `merge-refused:method-not-allowed`, `unresolved-review-threads` or `native-merge-queue-method`. The lane's own CI gate passed before it reached that merge step, so the red check does not outrank the refusal: the PR stays at `085-needs-decision` and the check is named in the entry comment's head digest), DCO sign-off missing, merge conflict (`conflicting` / `needs-rebase`, or a sentinel- or hold-gated head GitHub reports `dirty`) | `071-needs-author` (`author/human`) / `072-returned-to-contributor` (`author/clanker`); `070-fixing` when self-authored or `author/hive`. The 072 nudge lists every reason. Moving 085/090 → 071/072 is not a regression |
| after the rows above, in the stage pass: the swarm's verdict changes_requested/reject at the head of a PR another bot opened (a `review.bot_authors` login that is not this hive's App, with no agent attribution and no adoption), and no person's change request on that head | `085-needs-decision`, reason `bot-author:finding`. The bot rewrites its branch and cannot act on a review, and the fixer never pushes to it, so the PR does not wait at 071 on an author that never answers. The once-per-head decision comment (write-back gated as `needs_decision_comment`) names the finding and the options: fix it on the base branch so the bot's next run brings it in, merge it as is by hand, or close it. The tracker disables *Give direction* on it |
| after the rows above, in the stage pass: another bot's PR (a dependency bot's branch, a login `review.bot_authors` names exactly (its `*[bot]` pattern does not count, so a contributor agent posting as an App is not taken for a bot) or an `auto_merge.trusted_bot_authors` login; not this hive's App or agents, not a contributor agent, not adopted) that a lane handed to a person because only a person merges it (`human-merge-required`, for example `needs-owner-merge`, or a manual-merge lane rule no trusted merger's approval releases: an owner-approval human-merge path or a workflow-path fence an approval releases is not one, since after that approval the lane merges past a red optional check itself), which the human route sent to its fixing stage only for red checks (reason `check-failing:<check>`), where every red check concluded `failure` or `timed_out`, the base branch's required set is known and not empty and holds none of them, nothing is still running and no required check is missing, and there is no gate (hold, `blocked`, sentinel alert), conflict, refused merge, fork guard, `changes_requested` or `requires_human` verdict, decision question or person's change request on the head | `085-needs-decision`, reason `bot-author:optional-red:<check>` (the first red check). This PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive never pushes to a branch another bot regenerates, so 070 "the hive fixing this head" (the self-authored lane sweeps trusted bots) or 071 left it with nobody on it and out of the person's inbox whenever the check went red ([projectbluefin/dakota-iso#417](https://github.com/projectbluefin/dakota-iso/pull/417)). The once-per-head decision comment (write-back gated as `needs_decision_comment`) names the check and the options: merge it by hand if the failure is acceptable, re-run or fix the check (on the base branch, so the bot's next run brings it in), or close or hold it. Once parked, the park stands on that head (no 060 and back) while the checks re-run or the check digest or the required set cannot be read; only positive evidence ends it: a green head, a new head, a red required check, a required check reported missing, a gate, a reviewer verdict or question, a person's change request, or a lane reason other than a person's merge. The comment is built from the reason alone, so it is never edited while the park is kept. The tracker disables *Give direction* and *Approve* on it. A red required check keeps its 070 / 071 row, and a bot's PR the lanes merge on their own past a red optional check (no human-merge rule; reason `optional-check-failing:<check>`) is never held here |
| no verdict for this head yet, or nothing has reported on the head (just pushed) and the verdict is neither `requires_human` nor approve | `050-review-pending` — never 090 without a current-head approve |
| verdict `requires_human` at the head (even on a fresh head nothing has reported on yet, [#13115](https://github.com/hivecommons/hive/issues/13115)), no reviewer configured, or a non-trust human-only lane rule | `085-needs-decision` + one entry comment naming the decision ("Needs a decision, not a merge: the reviewer asked for a human decision.") |
| a head GitHub reports `dirty` that nothing above sent back (gated or not) | the author's fixing stage for the conflict (070 / 071 / 072), never 060 or 090: neither the hive nor a person's merge click can land it |
| everything above clean but a hold-class label on the PR, except `ready-for-review` | `085-needs-decision`: a person must lift the hold before the PR is ready for human merge. The hive's `ready-for-review` hand-off label alone does not prevent 090. |
| everything above clean but a sentinel alert on the PR | `090-ready-for-human-merge`, held: the entry comment names the sentinel gate, which still stops the merge. |
| checks still running / unreadable, a required check (branch protection or ruleset) with nothing reported on the head (a PR opened with `GITHUB_TOKEN` triggers no workflow; projectbluefin/utah#1074), an approved head nothing has reported on yet (just pushed, or a first-time contributor's workflow runs waiting for a maintainer's "Approve and run"), or the lane's soak not yet elapsed | `060-reviewed` (not 095: that stage means the lane has *admitted* the head, which a trust-blocked PR never is) |
| everything above clean and only trust in the way | `090-ready-for-human-merge` + one entry comment: "Ready for a human merge: verdict approved @abc1234, 55/55 checks green, DCO yes, soak 1h0m0s elapsed. Blocked only by `role/newcomer` (below require_tiers)." When GitHub reports the head behind a base that requires up-to-date branches, the stage is still 090, but the comment adds "behind `main`" to the digest, says "Blocked by" instead of "Blocked only by", and says GitHub will not merge the head until `main` is merged into it ([projectbluefin/common#1619](https://github.com/projectbluefin/common/issues/1619)) |
| everything above clean and a person merges for another reason: the repo's hive auto-merge is off, the repo refuses the merge method, branch protection wants a review the hive cannot give, the App lacks the merge permission, a reviewer deferred | `090-ready-for-human-merge` + one entry comment that states that reason in the same words the dashboard's gate cell uses (`prstage.HumanMergeReasonWords`), e.g. "Auto-merge is off for this repo, so a person merges.", instead of "Blocked only by `role/…`" ([projectbluefin/website#1036](https://github.com/projectbluefin/website/pull/1036)) |

The entry comments are posted once per stage visit (a flip 085 ↔ 090 is a
new visit) and never as a GitHub review: the hive does not approve on a
maintainer's behalf. Three paths write Prow's `lgtm` and `approved` labels
under the hive's account. Two of them are started by a person: the
auto-merge queue, which an *Approve and let hive merge* starts and which
has written both labels since
[#25635](https://github.com/hivecommons/hive/issues/25635) with no OWNERS
check, and — on a Prow-managed repository with
`review.operator_approval_labels.label_write` on, the owner's confirmation
of that mechanism — a person's dashboard approval, where the hive writes
the labels itself only for an approver its checks take
([#27979](https://github.com/hivecommons/hive/issues/27979)). The third
needs no person to start anything: the [merge-gate self-satisfaction pass](../hive-merge.md#prow-merge-gate-self-satisfaction-lgtm--approved),
run in the auto-merge sweep, labels a PR whose own state is ready through
the one rule the Activity Monitor row reads — the hive's own, a trusted
author's, or an author a merge lane has admitted for that head (its per-PR
admission, or the lane author rule's trust), so a contributor-lane PR whose
swarm review approves the head is labelled with nobody starting anything,
and with `merge_gate_self_satisfy_stage_050: true` (default off) one still
sitting at `stage/050-review-pending` too
([#28600](https://github.com/hivecommons/hive/issues/28600)). Outside
those, prow/tide see nothing until a person acts. The 090
comment's closing line asks for `/lgtm` `/approve` only when the PR wears
one of Prow's plugin labels (`approved`, `size/*`, `do-not-merge/*`,
`ok-to-test`, `needs-ok-to-test`, `tide/*`); otherwise it asks the person to
approve and merge it on GitHub, since nothing in that repository answers
`/lgtm` ([projectbluefin/actions#757](https://github.com/projectbluefin/actions/pull/757)). The
check digest costs two REST calls per head and is cached 10 minutes; it is
read only for human-routed PRs.

The 085 comment always names a cause. A PR the stage pass holds at 085 on
the same head, after the lane's own route came back without a decision, is
re-parked with the reviewer's `requires_human` verdict, finding and question
from the stage pass's verdict read. A route that still reaches 085 with no
reason renders "Needs a decision, not a merge: the reviewer asked for a human
decision." and the hive logs a warning naming the PR, head and lane reason
([projectbluefin/fsdk-containers#553](https://github.com/projectbluefin/fsdk-containers/pull/553)).

### `role/*` — would the hive auto-merge this?

One per PR, derived from what the lane used for admission (registry tier,
claim-marker `tier=`, trusted-author list, App-authored), recomputed with the
stage but written only on change:

| Label | Source |
|---|---|
| `role/trusted` | App-authored or self-authored lane; trusted-author lane allowed the author; registry/claim tier in the contributor lane's `require_tiers` (default `trusted`, `merger`); or contributor-lane auto-promotion after `auto_merge.contributor_tier.auto_promote_after_merged` clean merged PRs with no reverts or sentinel alerts → auto-merge eligible. Paired with `author/clanker`, it also lets Hive post `/ok-to-test` for same-repo `action_required` workflow runs from trusted automation; the repo-local self-contained `hive-ok-to-test` workflow approves them with `GITHUB_TOKEN`, while fork heads and `sentinel-alert` PRs are excluded. |
| `role/contributor` | registry/claim tier `contributor` → needs human lgtm/approve |
| `role/newcomer` | registry/claim tier `newcomer` |
| `role/untrusted` | no claim and no registry profile (external PR), `revoked`, or not a trusted author |

**Renamed from `author/<tier>`** ([#12581](https://github.com/hivecommons/hive/issues/12581)).
The old prefix conflated trust with authorship: `author/trusted` sat on PRs a
maintainer pushed by hand and on PRs a contributor's clanker opened under that
contributor's login. Trust is now `role/*`; `author/*` says who wrote it (next
section). Migration is automatic: every reconcile that writes a PR removes a
retired `author/trusted|contributor|newcomer|untrusted` and adds the `role/*`
equivalent in the same write; `stagelabels.RoleOf` still reads the old
spelling until then so a claim hook never drops the tier. The role names are
not configurable.

### `dco` / `no-dco` — the hive-owned sign-off signal

One per PR, written by the stage pass from the PR's **commits** — not copied
from any CI context or bot label ([#12542](https://github.com/hivecommons/hive/issues/12542)).
On Forgejo the stage pass does not read commits; there the Forgejo queue pass
is the only writer of `dco`, applying it with the automerge label after an
approving verdict (see [forge-app-setup](../forge-app-setup.md)).
On each new head the pass reads the PR's commits once (cached per head in
the stage store) and counts the non-merge commits without a `Signed-off-by:`
trailer:

| Label | Colour | Meaning |
|---|---|---|
| `dco` | green (`role/trusted`'s `#0e8a16`), description "All commits are DCO signed-off" | every non-merge commit on the head carries a `Signed-off-by:` trailer, or its author repaired it with a remediation commit (below) |
| `no-dco` | red (`stage/stalled`'s `#d73a4a`), description "A commit is missing Signed-off-by — run `git rebase --signoff`" | at least one does not |
| `merge-method/merge` | stage orange, description "Hive merges this PR with a merge commit (mixed authorship, each commit self-signed); never squash" | the same commit read found App-linked commits signed as the App beside the contributor's own on a `role/trusted` PR, every commit self-signed, repo not `auto_merge.squash_only`: the lane merges with a merge commit (see the attribution paragraph under [Stage 07x by author kind](#stage-07x-by-author-kind)). Reconciled per head like the DCO pair; left as found while the commit check is unread. |

The pair is mutually exclusive. A missing sign-off is the one author-side
gate the hive decides **without waiting for CI or a reviewer verdict**: the
PR goes to `stage/071-needs-author` (human) / `stage/072-returned-to-contributor`
(contributor agent) — `070-fixing` when self-authored — with reason `dco-missing` on the first evaluation of the head,
and, for an `author/clanker` PR, the 072 nudge / relay `fix-pr` task names
the exact fix — `git rebase --signoff HEAD~<n> && git push --force-with-lease`
where `<n>` is the PR's commit count (a human-authored PR simply waits at 071
wearing `no-dco`; see "Stage 07x by author kind"). Signing and force-pushing produces a new head, which
is re-read and returns the PR to the normal path. A PR with no non-merge
commits, or whose commits could not be read, is *unknown*: its existing DCO
pills are left alone and no stage decision is made from DCO.

An author can also repair an unsigned commit with the DCO app's own *remediation
commit*: a later, signed commit that says "I, Name <email>, hereby add my
Signed-off-by to this commit: <sha>". Hive counts the repaired commit as signed
when all of these hold ([#29175](https://github.com/hivecommons/hive/issues/29175)):

- both commits have the same author email and the same GitHub account;
- the repository's `.github/dco.yml` sets `allowRemediationCommits.individual: true`
  (without that file, the one in the organization's `.github` repository counts);
- the DCO app's check passed on the current head.

A sign-off for somebody else ("On behalf of ...") is never accepted. The merge
gate and the `no-dco` label use the same answer. The nudge names the commits that
are still unsigned.

When a hive agent repairs a red `no-dco` PR (the FIX-BEFORE-NEW kick,
`redPRFixKick` in `cmd/hive/main_sweeps.go`), it signs off **only the commits
it authored**: `git rebase <base> --exec` amends with `--signoff` only a commit
whose author email is the agent's own lane identity. A commit someone else
wrote keeps exactly the trailers its author gave it, and the agent asks that
author on the PR to sign it off. A blanket `git rebase --signoff` appended a
bot `Signed-off-by` under a person's own and failed the "Sign-off survives the
squash" check ([#19102](https://github.com/hivecommons/hive/pull/19102)). The
sandbox push broker enforces the same rule: it refuses to push a commit that
carries the lane's `Signed-off-by` when another identity authored or committed
it (see [Sandbox isolation](../sandbox-isolation.md)).

On a **person's PR** (GitHub author not the hive App and not a bot) an agent
pushes no commit of its own and never re-signs the person's commits, unless the
PR carries `merge-method/merge`. The squash lands every commit under the PR
author, and the attribution check accepts only a human sign-off represented in
the squash (see [sign-off and authorship on multi-author and agent PRs](../dco-multi-author-signoff.md)),
so an agent's self-signed follow-up (a test fix or refreshed citations after a rebase, a
coverage fix) fails it just like a re-signed commit
([#19110](https://github.com/hivecommons/hive/pull/19110),
[#19102](https://github.com/hivecommons/hive/pull/19102),
[#19063](https://github.com/hivecommons/hive/pull/19063)). The agent may
rebase such a PR (replaying the person's commits with their own trailers);
any other change goes in a PR comment for the author. Every kick that sends an
agent to such a branch carries this rule (`stagelabels.PersonPRAgentCommitRule`):
the FIX-BEFORE-NEW block marks the row `person_authored`, and the targeted
re-engagement kick states it for any author. The rule is prompt-level for
agents that push outside the sandbox push broker, which only sees sandboxed
kicks.

For the stage pass itself, early DCO routing is per repo. It applies when a
`dco` / `DCO` context is in the branch's required checks or reported on the
PR head (the DCO GitHub App, Prow's plugin), or when
`governor.labels.stage.dco.required` says so:

```yaml
governor:
  labels:
    stage:
      dco:
        required:          # "owner/repo", bare repo, or "*"; overrides detection
          hivecommons/hive: true
          acme/playground: false
```

The automatic merge lanes apply the same per-repo rule before merging a
non-Hive PR: on a repo that requires DCO (the `dco.required` override above,
else a `dco` / `DCO` context seen by the head's CI walk), a `no-dco` label
or a non-merge commit without a `Signed-off-by:` matching its own author
refuses the PR with `contributor-lane:no_dco`. A head the lane has not
walked CI for is treated as required. The author gets the corresponding 071
or 072 stage; at 072 the nudge asks for sign-off. A `dco` label or approval
does not override this guard. On a repo without a DCO requirement the
`no-dco` label is informational and does not hold the merge
([#24229](https://github.com/hivecommons/hive/issues/24229)). A `[bot]`
author (Renovate, Dependabot, a trusted bot) is exempt, matching the squash
attribution policy: a bot cannot sign a DCO trailer and its squash stays
bot-authored, so the stage reconciler's own `no-dco` label does not stop it.

A PR that references or closes an open, same-repo issue labeled `blocked`
or held also stays out of automatic merge. The reason names the issue and
label. A PR approval can release `needs-human` or a decision park on the
issue, but does not lift a hold.

Independently, Hive rebuilds squash bodies to preserve branch
`Signed-off-by` trailers ([#18203](https://github.com/hivecommons/hive/issues/18203)).
The squash writer refuses a squash with no sign-off (`squash-unsigned`) where
the repo requires DCO or the head's checks cannot be read. This also applies
to the merge relay (`MergePR`).

Prow's `dco-signoff: yes` / `dco-signoff: no` (the Prow `dco` plugin's
hard-coded names, also written by the repo's DCO workflow) are **foreign**:
the hive never adds or removes them. #12544 tried to retire them from the
stage pass and produced a label war (#13125: the writer removed
`dco-signoff: yes`, Prow re-added it, every few minutes on every open PR),
so a PR on a Prow-gated repo shows both pills until the Prow plugin is
disabled in `plugins.yaml`. Readers (`stagelabels.DCOFromLabels`, used by
the merge-eligible export) honour the Prow pair when neither hive label is
present. GitHub cannot colour one label name two ways, which is why the red
case is `no-dco` rather than a red `dco`.

On a person's PR the write-back gate holds the stage and role labels until
the author opts in, but the DCO pair is exempt: it is a factual
commit-check verdict, so `dco` / `no-dco` is published even when the rest of
the plan is held back ([#22842](https://github.com/hivecommons/hive/issues/22842)).


### `author/*` — who wrote this PR?

One per PR, mutually exclusive, decided by `pkg/authorkind` from evidence the
hive already leaves on a PR. It is orthogonal to `role/*`: a trusted
contributor whose own hive opened the PR carries `role/trusted` +
`author/clanker`. Unlike the pipeline labels it **stays on merged and closed
PRs** — who wrote a PR is a fact about it, not pipeline state, and the hub's
revert-rate-by-author-kind drill-down (#12428) reads it.

| Label | Meaning | Example |
|---|---|---|
| `author/human` | a person pushed the PR themselves | a maintainer's hand-written PR |
| `author/clanker` | a **contributor's own agent** (relay) authored the PR under that contributor's GitHub login — "clanker" is the project's word for a contributor's agent (it is their clanker, not a hive) | mendezr's or Karibhou's relay-opened PRs: human login, `-- hive:` trailer |
| `author/hive` | **this repository's own hive** — the App or one of its agent lanes — authored the PR | `app/hivecommons-hive` PRs (except relay task PRs the App login merely pushed, rule 2 below), anything stamped `agent/<lane>` |

Detection rules, first match wins (`authorkind.Explain` returns the rule
name, logged at debug as `stage labels: author kind`):

1. author login is the hive's App login (`[bot]` suffix tolerated) →
   `author/hive`, unless rule 2's trusted relay evidence names this PR
2. trusted relay evidence: the hub's audit trail records a contributor relay
   pushing or opening this PR — including task-token PRs GitHub attributes to
   the App login. The record is written only by hub code after server-side
   verification, so nothing on the PR itself (body, title, labels) can forge
   it, and it outranks the App login and a stale `author/hive` label →
   `author/clanker`: a contributor's relay task PR keeps clanker attribution
   instead of reading as a native hive-agent PR (#29474)
3. an `agent/<lane>` ownership stamp is on the PR → `author/hive` (stamps the
   same pass strips as strays from a non-App PR, #12545, are ignored first)
4. `<!-- hive:origin hive=<id> -->` in the body: `<id>` is this hive's
   `hive_id` → `author/hive`; another hive → `author/clanker`
5. the visible `-- hive:` attribution trailer (what the hub's
   `ReconcilePRAttribution` stamps on every relay-reported PR) → `author/clanker`
6. the `🐝 **Hive Agent**` marker or a structured plain `**Hive Agent**` identity footer from `gh-wrapper.sh` → `author/clanker`
7. a `Generated by …` provenance line whose run link is under
   `<server>/<owner>/<repo>/actions/runs/<id>` and names a run in the PR's own
   repository on the PR's own server (a lookalike host does not count) →
   `author/clanker`: one of the
   repo's workflows opened it, even when a user PAT (used so the branch gets
   ordinary `pull_request` CI) made a person its GitHub author. Nobody pushes
   to such a branch by hand, so it takes the 072 / adoption path instead of
   parking at 071 on the PAT's owner, and the owner rule does not refuse its
   adoption (#17450)
8. the login has a contributor profile on this hive (runs a relay that
   targets it) → `author/clanker` (weakest signal; only reached with no marker)
9. a non-App `[bot]` login (dependabot, …) → no `author/*` label
10. otherwise → `author/human`

Names are configurable so a repo can spell them its own way; each must keep
the `author/` prefix (so the reconciler still owns it) and the three must
differ:

```yaml
governor:
  labels:
    author:
      human: author/human      # default
      clanker: author/clanker  # default
      hive: author/hive        # default
```

### Stage 07x by author kind

A red PR — CI red, changes requested, DCO missing or conflicting — lands in
one of three stages that mean the same thing ("the author must act") and are
reached and left through the same lane transitions. The author kind
(`author/*`, derived by the engine as `stageObservation.AuthorKind`) picks
the label, and with it the tracker word and whether the hive has anyone to
*interrupt*:

| Kind | Stage | Tracker word | Contributor nudge (`<!-- hive:contributor-nudge -->` + relay interrupt) | Offline adoption (074) |
|---|---|---|---|---|
| `author/human` | `stage/071-needs-author` | Needs author | no — plain wait on the person; they push or comment (a `role/trusted` human still gets one `<!-- hive:human-071-note head=… -->` comment per head naming the reason, always on and not gated on `ContributorNudge`, [#13636](https://github.com/hivecommons/hive/issues/13636); once the PR leaves 071 the note is retired: the quiet-mode `human-071-note` status-card section is dropped and a standalone note is edited to say it is superseded; a later return to 071 posts the note again, @-mentioning the author only for a new head or a new cause; a reviewer's `requires_human` question on a person's own PR is not a 071: it is the maintainer's decision at `stage/085-needs-decision`, whoever pushed the PR — unless the head conflicts with its base, which is this 071 within one sweep, because a conflicting PR cannot merge whatever the person decides ([#26482](https://github.com/hivecommons/hive/issues/26482)) — and the trusted-author lane's "will still merge" wording rides that 085 comment, [#20750](https://github.com/hivecommons/hive/issues/20750)) | no |
| `author/clanker` | `stage/072-returned-to-contributor` | Returned to contributor | yes — the contributor's clanker is poked to fix its own PR | yes — after the grace, the hive adopts |
| `author/hive` (and any self-authored PR) | `stage/070-fixing` | Fixing | n/a — the hive's own lanes rework the head | n/a |

The split also covers a head whose commits GitHub links to the hive App while
the PR author is someone else — a hive follow-up commit on the branch, or a
contributor who committed from inside a hive pod with the App's noreply
address (hivecommons/pluk#315 and the other OWNERS PRs of 2026-10-20). The
hive will not squash-merge such a head. On a repository that runs
`.github/workflows/dco-squash-attribution.yml`, the "Sign-off survives the
squash" check is red there too. The hive's notes name that check only when
the head's required or reported checks include it, because most managed
repositories do not carry the workflow. No hive push
lands on a non-App-authored branch (`review.fix_human_prs` does not authorize
one and the hive must not forge the author's `Signed-off-by`). Who put
those commits there decides the route. The author did when every App-signed
commit comes before anybody else's and the hive recorded neither pushing one
of them nor adopting the PR: a relay started its branch from a hive candidate
commit ([#27633](https://github.com/hivecommons/hive/issues/27633)). That head
goes back to its author like the author-made one below, and a maintainer is
asked only if the takeover that follows an unanswered `072` cannot clear it.
When the hive did — the contributor's own self-signed commits come before an
App-signed one, or the hive recorded pushing the head — the contributor has
nothing to fix, so the PR parks at `085` under `hive-signoff-attribution`
for a maintainer, with one `<!-- hive:maintainer-signoff-attribution
head=… -->` note per head naming what clears it (approve the head, merge
with a merge commit, or lift `auto_merge.squash_only`) and no contributor
nudge (projectbluefin/testsuite#991). In a repository listed in
`auto_merge.squash_only` a merge commit is not a route. The note for the
squash-only refusal itself (every commit self-signed, so only the policy
stood in the way) offers lifting squash-only or re-authoring the hive's
commits. Every other refusal (unsigned commits, a hive-only head, role, a
manual-merge rule, suppressed labels), in the 085 note and the
adoption-stalled note alike, keeps its own question but names the routes
that repo has: accept the squash and squash by hand with a message that keeps
each commit's `Signed-off-by` line (edited in the web UI, or passed with
`gh pr merge N --squash --body-file`; GitHub's default squash message and a
merge queue's squash can drop them), once the `Sign-off survives the squash`
check passes or an admin bypasses it where that check runs; re-author the
hive's commits under a maintainer's own sign-off and push a new head; or lift
squash-only, which also needs merge commits allowed on GitHub (repo settings
and branch ruleset). A hive-only head leads with re-authoring, since its
squash carries no sign-off from the PR author and fails DCO
(projectbluefin/bluefin-bling#200). Outside squash-only repos, when the lane
never merges the head unattended, approved or not — tests removed, a human-merge path, or a
`workflow-path` fence the owner's approval cannot release (toggle off, or
the App lacks `workflows: write`) — the note, and the adoption-stalled note
that carries the same ask, offer only the by-hand merge with a merge commit
and name the rule; an open sentinel alert is named as a label a maintainer
must clear first (projectbluefin/testsuite#1037). A head made solely of App-signed
commits the hive never pushed — a person's own commit made with the App's
identity — or one the author built on top of a hive commit goes back to its author by kind under
`hive-signoff-attribution`: `071` for a human, `072` for a contributor agent — never
`070`, where nothing can act. The human
gets one comment per PR (`<!-- hive:signoff-attribution -->`) with
the hive-signed commits by SHA and the exact fix: re-author and sign only
those commits (`git commit --amend --reset-author -s`, through
`git rebase -i` when the branch has other commits) and turn the bot's
`Signed-off-by` into `Co-authored-by`;
a new head rewrites that comment in place and appends an `updated …` line
(history capped at five) instead of posting another copy
([#17066](https://github.com/hivecommons/hive/issues/17066));
the contributor agent's regular 072 nudge carries the same ask. This hold
never keeps the head from being reviewed: reviewers are still offered it at
`071`, `072` or `085`, and a red "Sign-off survives the squash" check blocks
the merge but not the review. An adoption cannot
fix it by rewriting (the hive may not touch the contributor's authorship,
and a supersede would carry the same head), and the hive's own in-place fix
commits create exactly this shape — a contributor commit beside a commit
signed as the App (hivecommons/hive#13777). So on a **`role/trusted`** PR,
or any PR whose current head a trusted merger approved, whose head mixes the contributor's commits with App-linked ones, every
commit self-signed and the repo not in `auto_merge.squash_only`, the lane
elects a **merge commit** instead of parking the PR: it puts the hive-owned
`merge-method/merge` label on the PR, posts one
`<!-- hive:merge-commit head=… -->` note per head ("merge commit: mixed
authorship, each commit self-signed"), and the lane proceeds — the
`Sign-off survives the squash` check re-runs on the label event and accepts a
bot-authored, bot-self-signed commit under that label (nothing is squashed,
so nothing is misattributed; a human commit signed as the bot still fails),
and every merge sweep merges the PR with `merge_method=merge`, recording
the reason on the merge claim. The label is reconciled per head: a head
that no longer mixes authorship drops it, and only the hive writes it
(labels need triage). An already-parked PR — at `085` as
`adoption-stalled:hive-signoff-attribution` from before this rule — is
re-evaluated on the next sweep with no new head and no human un-park: the
election clears the escalation back to `074` and the lane carries on. When
the election is unavailable, the adopted head instead re-homes to an
App-authored superseder (`signoff-rehome`), keeping all commits and sign-offs
unchanged without lifting squash-only or role policy. Unsigned commits use
the separate DCO repair path. A self-authored PR stays `070`.

Only a contributor-agent PR has a hive on the other end, so only 072 gets the nudge
comment, the relay interrupt and adoption; a human PR at 071 just sits there
until someone pushes a new head (and then stalls per the dwell table like any
other stage). A hive-authored PR never reaches 071/072: it is 070. Should an
`author/hive` PR still carry 071 or 072 (kind learned late), the next sweep
re-derives it to 070; a human-authored PR found at 072 (pre-071 labels) is
moved to 071 the same way. 071 and 072 are "author-blocked" everywhere the
rules below name 072 — dwell/stall, needs-rebase → 07x, regression checks and
the tracker's **CI / Review** column, which prints the stage word next to the
author-kind icon.

**Merge-forward for trusted human PRs** ([#13636](https://github.com/hivecommons/hive/issues/13636)).
When a repo is listed in `auto_merge.merge_forward_trusted_human` and a
`role/trusted` + `author/human` PR on a same-repo branch is `dirty`
(conflicting), the trusted-author lane merges the base into the PR head
through the GitHub merges API: one new App-authored merge commit with the
App's `Signed-off-by`, no human commit rewritten. If the merge is clean the
PR waits for CI on the new head (`check-pending`); if git hits a real
conflict nothing is pushed and the author gets one
`<!-- hive:merge-forward-conflict head=… -->` comment naming the files both
sides changed, and the PR stays at 071. If GitHub refuses the merge because
the base changed `.github/workflows/` and the App lacks the workflows
permission, the PR goes to 085 as `workflow-permission` for that head, not
071. Fork heads are never written (the
071 note still explains the conflict). `behind` keeps using GitHub
update-branch. Default off.

When the hive adds a fix to a human author's branch it prefers a
merge-forward commit (base merged into the branch) or a GitHub suggestion
comment the author applies; it never pushes a direct fix commit it would
later have to strip from the human's history.

### Decomposed parents — closed by their children, never stalled

When an agent splits an issue into ordered children it files each child
through the issue-request relay with `parent: N`. The relay links the child
as a native GitHub **sub-issue** of `N`, records the link in the spoke's
`split-parents.json` ledger (#9840) and writes a `<!-- hive:parent N -->`
marker into the child body, so the relation is machine-readable three ways.
The prose "Decomposed into …" comment an agent leaves on the parent is for
people and is never parsed. The parent has nothing left to implement; it is
waiting on its children — which is not what `stage/stalled` means
([#12857](https://github.com/hivecommons/hive/issues/12857): #12361 sat at
`stage/010-actionable` after all four children merged, was marked stalled
because its own timeline was quiet, and had to be closed by hand).

The issue stage sweep reads GitHub's `sub_issues_summary` block (total /
completed) off the same list payload it already decodes — no extra reads;
when the block is absent it inverts the ledger and the body markers against
the open-issue snapshot instead — and then:

- **Some children open** → the parent keeps whatever stage the table above
  gives it, is **never** marked `stage/stalled`, and an existing
  `stage/stalled` comes off. The store reason reads `…; waiting on 2 open
  child issue(s)`.
- **Every child closed** (any `state_reason`) → the sweep re-reads the
  children live (sub-issue list, or each ledger child), strips the parent's
  `stage/*` labels, closes the parent as **completed** and leaves one
  budgeted comment: `<!-- hive:parent-autoclose -->` / `All children
  delivered: #12394 → PR #12413, #12396 → PR #12421, …` (the PR is the merged
  PR GitHub lists as closing the child; omitted when none is known). An
  issue stays an issue: parents never move to `stage/090-ready-for-human-merge`,
  which is a PR stage. The reporter-confirmation close gate still applies to
  a human-filed bug parent; a refused close is retried next cycle and no
  "delivered" comment is posted until the close succeeds.
- **No children** → nothing changes.

The same relation keeps a parent from being handed out or marked done while
a child is open. The contributor offer path withholds it as a `tracker`
(detail `has N open sub-issues`), on the assignment path and in the queue
alike, whether the children are native sub-issues a maintainer linked by
hand or ones the hive split. The PR-claim label sync does not give the
parent `hive/likely-done` for a merged PR that claims it, and takes off one
it carries. A merged PR that names the parent with a closing keyword does
not close it either, by either path that used to: close-on-merge posts no
`Fixed by` or awaiting-confirmation comment, adds no `hive/likely-done` and
does not close while a sub-issue is open (result `skipped`, reason
`open_sub_issues`, read from the sub-issue summary on the issue payload it
already fetches), and this sweep's own merged-PR close (the
`<!-- hive:closed-by-merged-pr pr=N -->` comment and the close described
for 030) is skipped for it, so the parent drops its merged claim and waits
at its unclaimed stage, never stalled; that move (040 or 030 to 010,
`…; waiting on N open child issue(s)`) is recorded as progress, not as a
regression, and gets no regression note. A contributor's "already done"
verdict on it records no claim,
applies no `hive/likely-done` or already-done label, posts no comment and
closes nothing: the parent closes through the sweep above, when its children
have. A webhook re-read of the parent keeps the sub-issue count on its row,
so the relation holds between enumerations too.

Reopen the parent if something it asked for is still missing. A parent a
person reopens after a hive auto-close is **never auto-closed again**
([#18869](https://github.com/hivecommons/hive/issues/18869)): once every
child is confirmed closed the sweep reads the parent's timeline (one read,
only at that point, cached per parent) and keeps it open when a non-bot
`reopened` event follows the `<!-- hive:parent-autoclose -->` comment (or a
bot's close). The timeline is the record, so the rule survives restarts;
an unreadable timeline means no close that cycle. This holds under every
config value below.

**Epics and holds are never auto-closed.** An issue labelled `epic` (any
case) or `hold` stays open for a person to close, with all children closed.
Per repo, `repos.<repo>.parent_autoclose` chooses the policy:

| value | behaviour |
|---|---|
| `true` (default) | close a decomposed parent when all children are closed, except `epic`/`hold`-labelled issues |
| `epics_too` | also close `epic`/`hold`-labelled parents |
| `trackers_too` | `epics_too`, and also close tracker/umbrella issues that have no sub-issue children once everything they reference is finished (below) |
| `false` | never auto-close a parent in this repo |

Under every value, a parent labelled `hive/partially-addressed`, `proposal`,
`kind/proposal`, `rfc` or `kind/design` is never auto-closed by its children
([#22998](https://github.com/hivecommons/hive/issues/22998)), because such an
umbrella's children may cover only part of it. The exception is a
Spek-published RFC, whose body carries the `<!-- spek:publish ... -->` marker
with no `task=`: its children are the whole plan, so it closes as completed
with its last child even when it wears an RFC or proposal label, and it needs
no `epic` label to stay unclaimed meanwhile
([#23569](https://github.com/hivecommons/hive/issues/23569)). The sweep reads
the marker from the enumeration whichever list the RFC came in, including a
work-detail row that carries no body
([#23709](https://github.com/hivecommons/hive/issues/23709)). When the RFC
carries a plan (`<!-- spek:plan ... -->`), it also waits until every planned
task has a filed sub-issue carrying that task's Spek child marker: closed
children alone, or an unrelated sub-issue in a missing task's place, do not
close it while a task is still unfiled
([#23693](https://github.com/hivecommons/hive/issues/23693)). A child closed
as not planned counts as closed, as for any parent. `hive/partially-addressed`,
`epic` and `hold` keep such an RFC open as they would any parent.

**Checklist boxes tick as children complete.** When a tracked parent (a
decomposed parent or a Spek RFC) lists its children as a task list
(`- [ ] #N title` or `- [ ] owner/repo#N title`), the sweep ticks a child's box
once that child closes as completed
([#23562](https://github.com/hivecommons/hive/issues/23562)). Only lines whose
leading reference is one of the parent's own children change, and only from
`[ ]` to `[x]`; other boxes (requirements, acceptance criteria, fenced
examples) are never touched, and nothing is ever unticked. A child closed as
not planned or as a duplicate stays unticked. The hive records each child it
ticked in a hidden `<!-- hive:checklist-ticked ... -->` marker in the body, so
a box a person unticks afterwards stays unticked. The edit is the
`parent_issue_edit` write-back kind. Ticked boxes never close a parent on
their own: the task-list sweep leaves an issue with an open sub-issue alone,
and the parent closes through parent auto-close as above.

```yaml
repos:
  torch-spyre/spyre-inference:
    parent_autoclose: false
```

You can also set it without editing YAML: Settings, Repos tab, "Parent auto-close"
(owner only). Each monitored repo has a choice of "Close finished parents
(default)", "Also close epics and holds", "Also close trackers whose work is done" and "Never auto-close parents"; saving
applies it without a restart and is recorded in the audit log. Issues marked as
tracking issues (`hive/tracking`, the `<!-- hive:tracking -->` marker, or "Keep
this issue open") are never auto-closed under any value.

The dashboard does not yet show a "kept open: reopened by <login>" pill; the
kept-open decision is logged (`decomposed parent kept open`).

**Trackers and umbrellas with no sub-issues (`trackers_too`).** Many umbrella and
audit trackers are not decomposed parents: they have no sub-issue children and
are referenced by `Refs`-only PRs. Under v5 a merge never closes an issue, so
with `repos.<repo>.parent_autoclose: trackers_too` the sweep computes "done"
from the state of what the tracker references, never from close keywords. It is
off unless you choose it, and nothing changes for any other value.

- *Which issues are read.* Only an issue that announces itself as a tracker: one
  the shared umbrella classifier recognises (`umbrella`, `tracker`, `epic` or
  `meta-tracker` label, the `<!-- hive:umbrella -->` marker, a `[Tracker]`-style
  title prefix, or a task list of two or more issue references; see
  `hub.contribute_umbrella`), an `audit` or `roadmap` label, or a `close_when`
  checklist. A design or feature issue that merely has `Refs` PRs is never
  closed this way, because a `Refs` PR is partial work by definition.
- *The reference set.* With a `close_when` heading (or `close_when:` line) in the
  body, the checklist under it is the whole set: the tracker is done when every
  item is ticked or, for an item naming an issue, closed, or for an item naming
  a PR, merged. Otherwise the set
  is every task-list item that names an issue or PR plus every PR that
  references the tracker with `Refs`, a closing keyword or `Part of`. The tracker
  is done when that set is non-empty, every PR in it is merged and every issue
  in it is closed. A PR closed without merging delivered nothing: named in the
  task list it keeps the tracker open, and one that only references the tracker
  is left out of the set, as an abandoned attempt
  ([#26430](https://github.com/hivecommons/hive/issues/26430)).
- *Safety.* `hive/tracking` issues (label, `<!-- hive:tracking -->` marker, "Keep
  this issue open") and `hold`-labelled issues are never closed, even though
  `trackers_too` implies `epics_too`. A tracker a person reopened after a hive
  auto-close is never closed again. An unreadable reference or timeline, or more
  than 50 references, means no close. Reads are cached per tracker, and the close
  needs the same finished evidence on two fresh reads 15 minutes apart, so a
  tracker is not closed between two PRs landing.
- *Audit.* Before closing, the hive posts one comment (carrying
  `<!-- hive:parent-autoclose -->`) listing every referenced issue and PR with
  its state, then closes the tracker as completed. Reopening it is final.

Closing done-but-open issues that sit in `stage/040-covered-by-pr` when the
covering PR merges is not part of this rule.

### `stage/stalled` — "nobody is working this"

On a PR, `stage/stalled` means **no activity by anyone but the hive for the
stage's dwell**: no head push, no comment, no review or reviewer verdict, no
CI status change and no label change for the time in the table
(`governor.labels.stage.dwell.<slug>` overrides it; `0` = never). On an
issue in its own stages (010–030) it still means "sat in the stage past the
dwell" (see above): the issue list payload has no activity signal the hive
does not bump itself.

- **Never while the item is waiting on the hive.** Required checks still
  running, or `050-review-pending` with no reviewer verdict for the current
  head, are waits on the hive's own lanes, not on a person — so they cannot
  stall whatever the elapsed time (specimen:
  [#12417](https://github.com/hivecommons/hive/pull/12417), 6h at 050 with CI
  green and no verdict, wrongly marked stalled). At 050 the label is possible
  only once the verdict exists and nobody acted on it for the dwell.
- **Hive-owned review fixes keep cycling.** A PR the hive owns — including an
  in-place `stage/074-adopted-by-hive` contributor branch — is not waiting for
  a maintainer `/lgtm` or `/approve`. A review verdict of `changes_requested`
  keeps an adopted PR in the fixer's work list every cycle until a new head
  lands. Existing pending fix rows are replaced with the next bounded attempt
  (adopted PRs at once; any other hive-owned PR once the row is older than
  `review.pending_fix_ttl`, default 2h, with the head unchanged);
  once the attempt cap is exhausted (the dispatcher's `fix-attempts-exhausted`)
  and no fix is running, the PR is visibly parked for a human at 085 with
  reason `fixer-exhausted:<N>`, not left silent. For an adopted contributor
  PR the head's verdict also becomes `requires_human` ("fix cycle cap
  reached (6/6)"), so a maintainer's GitHub **Approve**, `/hive approve` or
  `/hive decision approve` on that head releases it; the hive never
  re-authors a contributor's PR. Its decision comment and tracker row lead
  with Approve and offer no *Give direction*. At the cap the dispatcher
  refuses further fixes, with two exceptions. A person's direction recorded
  on that head after the newest fix was kicked (for example
  `/hive decision <direction>`) earns exactly one more fix, spent by the
  kick it allows (hivecommons/hive#23538). And when the attempt that spent
  the cap closed its findings and the review of the head it pushed blocks
  only on new findings that each name a concrete fix, the hive's own PR
  earns one more fix limited to those findings (hivecommons/hive#23643).
- **Cleared at once on any activity.** The next cycle that sees a new head,
  a new comment, a new review submission (an Approve / Request changes with
  only a body counts: the comment counters miss it) or a changed
  verdict/CI/label set removes it. The automerge engine's own comments
  (stage notes, nudges, regression lines, rebase requests, stale-approval
  and hold-release notes) and the hive app's own reviews do not count,
  whether posted before or after the cycle's reconcile; a comment from
  another hive process (the reviewer swarm's review comment, a merge note)
  is indistinguishable from a person's in the comment counter and does —
  so a stall can only come later than the rule says, never earlier.
- **No `updated_at`.** "Last activity" is derived from the head SHA, the
  PR's comment counters, the review submissions the lanes list (not every
  lane path lists them; a review seen by none is caught by the next cycle
  that does) and the verdict/CI/label digest the lanes already
  fetched — never `updated_at`, which GitHub bumps for the hive's own writes
  ([#12491](https://github.com/hivecommons/hive/issues/12491)). A change is
  dated by the cycle that first observes it (at most one sweep interval
  late; the list payload carries no commit or comment timestamps). State
  lives in `/data/stage-labels.json`; no extra API calls.
- `governor.labels.stage.stalled.require_quiet: false` restores the older
  rule (dwell measured from entering the stage); waiting on the hive still
  never stalls. The review queue's `stage.stalled` / `stage.past_dwell` and
  the `hive_held` count follow the same dwell overrides and `require_quiet`
  setting as the label.
- Only a stall in `080-awaiting-merge-admission` is explained in a comment
  (`<!-- hive:stage-stalled -->`, `stage 080-…: no activity for 30m0s: <lane
  reason>`), because that stall is the hive's fault, not the author's.
- **When the hive is the holder** — an item past its dwell *while* waiting
  on the hive — the PR gets no label. The engine logs one warning per item
  (`stage labels: PR waits on the hive past the stage dwell — reviewer lane
  needs attention`), counts it in `/api/review/queue` as `hive_held`, and the
  review-queue entry carries `stage.waiting_on_hive` + `stage.past_dwell`
  (rendered as a red "waiting on hive Xh" pill). That is the signal to look
  at reviewer capacity/cadence, not at the author.
- **Backward moves** (e.g. `100 → 070` because a new head went red) are not
  labels. The hive posts one short idempotent comment carrying
  `<!-- hive:stage-regressed -->` — `stage 100-merge-queue → 070-fixing:
  check-failing:unit` — and records the hop in the item's history
  (`stage.history[]` on the review-queue entry, newest last, capped at 12).
  Leaving a repair stage (`070`/`071`/`072`/`074`) for `050`/`060` is the repair
  route itself and is not commented; nor is a move *between* `070`/`071`/`072`
  (`070 → 071`/`072` when the author kind is learned late) — that re-attributes who owes the fix, it does not
  knock the head back.
- **A decomposed parent with an open child never stalls** (see above): it
  is waiting on its children, not on a person.
- **Filter `label:stage/stalled` across repos = every PR a person has
  walked away from, plus every issue that sat in 010–030 past its dwell.**

### Off the happy path: 072 → nudge → 074 → takeover

When a contributor-agent PR goes red the hive does not just relabel it (a human-authored one goes to `stage/071-needs-author` and waits) (full flow in
[hive-merge.md](../hive-merge.md#stage-labels)):

1. `stage/072-returned-to-contributor` and ONE `<!-- hive:contributor-nudge
   reason=<slug> head=<sha> n=<1|2> mode=<comment|queued|spawn|preempt> -->`
   comment per PR and reason class @-mentioning the author with the failing
   checks / review asks and "reply here or push a new head". On a review-swarm
   `changes_requested` the review asks list the verdict's findings
   (`review finding: path:line title`), or the blocking reviewers' summaries
   when it has none, and they do so on a PR a sentinel alert or a hold label
   holds too (see [hive-merge.md](../hive-merge.md#stage-labels)). When the CI gate
   names no check (a base branch with no required checks), the nudge lists
   the checks that are red on the head instead of the gate's `check-failure`
   token. A new head or a
   changed reason **edits** that comment in place (no notification) rather
   than posting another; re-nudged once more after
   `governor.labels.stage.contributor_nudge.renudge_interval` (default =
   `auto_merge.nudge_repeat_after`, 72h) if the same condition persists,
   then no more — **cap: 2 nudges per PR + reason**. `mode=` records how
   the relay side was handled so the comment itself answers "did their
   agent get interrupted?".
   `governor.labels.stage.contributor_nudge.enabled: false` turns the
   comment and the relay task off; the stage label still moves.
   Failing checks are one class whatever the lane's prefix
   (`check-failing`, `required-check-failing`, `optional-check-failing`),
   keyed on the failing-check set (hivecommons/hive#17328): the marker adds
   `checks=<digest> attempt=<n>`, the same set red on another head or a
   check joining the set on the same head edits the comment (the relay is
   not re-dispatched for the same head), and a *changed* set on a new head
   within `governor.labels.stage.contributor_nudge.ci_failure_cooldown`
   (default 6h) is folded into the comment too; after the cooldown it
   counts as a fresh nudge. The ledger lives in the stage-label store, so
   a restart does not re-nudge. The CI gate's bare tokens (`check-failure`,
   `status-error` and the like, emitted when the base's required-check set
   is unknown) are the same class (hivecommons/hive#22886): a reason
   flipping between `check-failure` and `check-failing:<name>` on one head
   is a flap, not a new nudge and not a new `fix-pr` task.
   A red head that is not the author's to fix is re-run instead of nudged:
   when every red Actions run on it was cancelled (a runner shutdown,
   hivecommons/hive#22622, at most twice per head), the hive's own scanner
   triaged every failing check as transient (`hive-ci-transient`,
   hivecommons/hive#22886, once per head, whatever the runs concluded), or
   the PR is approved and otherwise ready and every red run on the head
   concluded `cancelled` or GitHub's own `stale` (a cancelled required
   check, caller `hive:cancelled_check_rerun`, once per head, never for a
   `failure`/`timed_out` run or a held PR; the wait is recorded as
   `check-cancelled:rerun`, which classifies as CI pending so the board
   shows the PR progressing at 050/060 — hivecommons/forager#145), the
   hub re-runs them through the Actions API — the failed jobs of a
   `failure`, the whole workflow of a `cancelled` or `stale` run, which has
   no failed job to re-run — and a nudge the head was due is held while
   that re-run is in flight or the runner queue is saturated (the
   approved-PR cause reaches no nudge: the PR waits at 050/060 as
   `check-cancelled:rerun` instead). The re-run is a `ci_rerun` write-back
   on the contributor's PR: where the gate refuses it (by default a
   contributor PR needs the review opt-in label), or the head's budget is
   spent, the nudge proceeds.
   One outcome per head (hivecommons/hive#18872): a head the hive adopts
   anyway gets **no** "back in your court" comment. When the author's relay
   is offline or not registered here (live presence is known), adoption is
   enabled and nothing blocks it (no hold label, no fork guard, no workflow
   path, `maintainer_policy: adopt`), the `AutoAdoption` clock will adopt the
   head regardless of what the author does next, so the nudge is only
   *recorded* (the clock starts on it, the relay still receives its
   `fix-pr` task) and the adoption note is the author's one notification.
   An author whose relay is online keeps the nudge and the full online grace
   (`contributor_grace_online`), unless the relay is push-held from the PR's
   repository (hivecommons/hive#23927): it receives no `fix-pr` task there and
   the PR is adopted on the sweep that nudges its head (reason
   `contributor-push-held`). A withheld nudge is posted as soon as the
   adoption stops being certain (the relay reconnects, the adoption is held
   or blocked). The operator's "Let hive decide" ladder agrees: rung 5
   (`contributor-offline`, supersede now) only fires for an author who is not
   reachable, the same condition. This follows the documented rule that a
   contributor who has gone quiet is superseded now (#13975).
   **A contributor PR another open PR already covers is never adopted**
   ([#18900](https://github.com/hivecommons/hive/issues/18900), child of
   #18890: the hive adopted #18870 as #18879 while the owner's #18873 for the
   same issue was open). Before it adopts, the automatic path (`adoptContributorPR`,
   the executor behind the `AutoAdoption` clock) and the ladder (rung 5a,
   `covered-by-other-pr`, just before rung 5) look for another open PR, on the
   same base branch, that closes an issue this PR closes and is a person's (an
   owner or `author/human`, or an owner/member/collaborator not driving a
   clanker) or the hive's. If there is one the contributor PR is closed as a
   duplicate of it with one thank-you note that credits the contributor, and the
   head records the block `covered-by-open-pr` (tracker row: "another open PR
   already covers the issue"); a write-back gate refusal or a failed close
   leaves the PR open with adoption still off. The hive's own copy of this PR
   (`Supersedes #N`), a PR on another release line, another contributor's PR and
   a duplicate the merge queue holds behind this one do not count: "green first,
   then earlier-opened" only breaks ties between PRs of equal trust. With no
   competing PR but a live claim by a person or a hive agent on the issue, the
   ladder recommends leaving the PR open and names the holder, and the engine
   refuses adoption (`human-claim`, see [maintainer commands](../maintainer-commands.md#claiming-an-issue)).
2. Relay contributors (the author has a contributor profile and a live relay
   connection) also receive the diagnosis in their relay session as a
   `fix-pr` task with `priority: interrupt`. Presence = a relay heartbeat
   within `governor.labels.stage.presence_window` (default 15m); an offline
   or external author gets the GitHub comment only (`mode=comment`). The hub
   picks the delivery mode from what the relay advertised at DECLARE:
   - `mode=spawn` — the relay declared `parallel_sessions` and
     `max_parallel_fixes` (its `HIVE_MAX_PARALLEL_FIXES`, default 1, only
     when the backend has a headless entry point): a bounded parallel
     sub-session fixes the red PR while the primary session keeps its task.
   - `mode=preempt` — no parallel capability: the primary agent is told to
     park its current issue (WIP committed/stashed; the claim and lease stay
     alive), fix the PR on its existing branch with the same sign-off, print
     `HIVE_FIX_PR_DONE <task_id>` (or `HIVE_FIX_PR_FAILED <task_id> <reason>`),
     then resume. A headless primary cannot be interrupted, so the relay
     defers the fix and runs it before its next `ready`.
   - `mode=queued` — the contributor is over their fix budget (below); the
     task waits server-side and the PR carries stage 072 + the comment only.
   Protocol fields and client behaviour:
   [contributor-relay.md § fix-pr tasks](../contributor-relay.md#fix-pr-tasks).
   The interrupt machinery in this step and the adoption in the next are for
   `author/clanker` PRs only — there is a hive on the other end to interrupt
   or stand in for. A human-authored PR waits at `071-needs-author`;
   a Hive-authored or self-authored PR goes to `070-fixing`, where the
   Hive's own lanes repair it. Neither gets the contributor relay nudge or
   offline adoption. Human 071 comments still follow the per-head rules in
   ([Stage 07x by author kind](#stage-07x-by-author-kind)).
3. If the author stays unavailable the hive adopts the PR
   (`governor.labels.stage.adoption.enabled`, default `true`). "Unavailable"
   is decided against the contributor's **live** presence on the hub at
   every sweep, not a snapshot taken when the nudge went out
   (hivecommons/hive#12527: the author's relay was polling for work during
   the nudge and dropped off 30 minutes later; a snapshot-based grace kept
   the PR at 072 indefinitely). The marker records which rule fired:
   The author's repository role does not change this. **Contributor-agent PRs are
   adoptable on disconnect regardless of the owner's repo role**
   (`governor.labels.stage.adoption.maintainer_policy`, default `adopt`;
   owner decision 2026-10-28 on hivecommons/hive#14524, where a
   maintainer's own `author/clanker` PR sat at 072 for 26h with its hive
   gone while every sweep logged "author maintains the repository; not
   adopting"): a PR a contributor's clanker opened is the hive's to stand in
   for when that hive goes away, whoever owns the account. `ask` holds a
   maintainer's PR for an owner's decision instead — the stage record
   notes `author-is-maintainer`, the activity monitor row reads
   "waiting on @author (maintainer, offline 26h) — adopt?" and its menu
   offers **Adopt now**, which sets `adoption/supersede` (the owner-delegate's
   own request label) so the next sweep adopts as `contributor-offline`.
   The question has a deadline: unanswered for the same wait the author had
   (`adoption.after_offline`, `adoption.after_unregistered`,
   `contributor_grace_online` or, with no presence reported,
   `contributor_grace_offline`, counted from when it was asked), the hive
   adopts the PR (hivecommons/hive#27329).
   `governor.labels.stage.adoption.ask_wait` gives the question its own
   deadline instead (for example `24h`); `"0"` removes the deadline, so the
   hive waits until somebody answers (hivecommons/hive#27407) — while the
   author's relay is connected. A registered relay that is offline (or
   push-held from the repository) cannot answer or push, so the question then
   gets the offline wait, `adoption.after_offline` counted from the question
   or the relay's last heartbeat, whichever is later; the row shows that
   countdown and a reconnect removes it again (hivecommons/hive#29304). A
   connected relay is not progress either: a relay can heartbeat for days
   while nobody pushes (hivecommons/hive#29407: four returned-to-contributor
   rows sat claim-pinned for 17h on relays the tracker called "online"), so
   a connected relay that pushes nothing and whose author says nothing on
   the pull request gets the idle wait, `adoption.ask_idle` (the online
   grace `contributor_grace_online` by default; `"0"` waits however long),
   counted from the question or the author's last word on the pull request,
   whichever is later — a push re-asks on the new head and a comment, review
   or reply from the author moves the time. That word is noted once the bound
   has run out, not as it is written, so the countdown a row shows can lag a
   newer comment; the sweep re-reads the author's words before it takes over,
   so a word the countdown had not counted yet still stops the adoption. One comment per head
   (`<!-- hive:adoption-ask head=<sha> -->`) tells the author the takeover
   time, if there is one, and how to answer; the clock starts only once that comment is posted.
   Releasing it to the fix queue or rerouting it answers the question for
   that head. A `hold` label stops the adoption only while it is on: it does
   not answer the question or stop the clock, so if the hold comes off after
   the takeover time, the next sweep adopts the PR without asking again;
   a `needs-human` or `do-not-merge/*` label a person applied stops it the
   same way, for as long as the label is on (the hive's own `needs-human`
   parks do not — it applies that label itself when parking a PR at 085 —
   and neither does prow's `do-not-merge/work-in-progress` draft mirror;
   hivecommons/hive#27407);
   `never` is the earlier hands-off rule (projectbluefin/utah-packages#619):
   never adopt, and release an existing adoption of a maintainer's head.
   Under every setting a human-authored PR (no `author/clanker`) is never
   adopted.
   The activity monitor shows the same presence the adoption rules read, so
   the operator can anticipate the next move ([hivecommons/hive#15051](https://github.com/hivecommons/hive/issues/15051)):
   every PR row waiting on a named person (071, 072, 017) carries
   `presence{login, state, kind, since, last_seen, next, adopt_at}` and
   its waiting-on pill an indicator before the `@login` — a filled **dot**
   when the author's contributor agent is online (`next: wait`: the hive waits for
   them through the online grace), a filled **square** when it is offline
   (`next: adopt`; `adopt_at` is the projection of the rule below, and the
   tooltip reads "@hanthor's clanker: offline 26h — hive will adopt at
   15:10 (in 38m)"), a **hollow ring** when no contributor agent is registered here
   (a human's PR: "no clanker registered — waiting for a human reply", pill
   `waiting on @zoe (human · no clanker)`; another hive's PR: the
   unregistered clock). A held adoption (`never`, `adoption.enabled: false`,
   or `ask` while the question has no deadline — `ask_wait: "0"` with the
   idle bound off (`ask_idle: "0"`), or no relay registered) keeps
   `next: wait` with no `adopt_at`, so the indicator
   never promises an adoption the pill text denies; once an open `ask`
   question has a deadline, `next` becomes `adopt` with that `adopt_at`.
   An operator can end the wait early from the activity monitor
   row (hivecommons/hive#15038): **Adopt now** (decision API `adopt` with
   `force: true`) posts `<!-- hive:adoption-requested by=<login>
   force=true -->`, sets `adoption/supersede` and marks the stage record
   forced, so the next sweep adopts at once in supersede mode whatever the
   author's presence, the grace windows or `maintainer_policy` say (`hold`
   still blocks it, and so does a `needs-human` or `do-not-merge/*` label a
   person applied); the marker that follows reads `reason=operator-forced
   by=@<login>` and, when the author's hive is online, the adoption comment
   says the maintainer took it over. **Reroute** (decision API `reroute`
   with `to: <login>|any`) hands the follow-up work to another online
   contributor agent's fix queue and posts `<!-- hive:rerouted to=@X by=@op
   reason=… -->` on the PR; if that relay has not picked the task up within
   `governor.reroute.pickup_timeout` (default 30m) the hive posts
   `<!-- hive:rerouted to=@X by=@op lapsed=true -->` and falls back to
   Adopt now on its own.
   - `reason=operator-forced by=@<login>` — an operator's Adopt now (or the
     reroute pickup fallback acting for them); presence, grace and
     `maintainer_policy` were not consulted;
   - `reason=contributor-offline` — the author has a contributor profile
     here and no relay heartbeat within `governor.labels.stage.presence_window`:
     adopted `governor.labels.stage.adoption.after_offline` (default 15m)
     after the later of its last heartbeat and the first nudge;
   - `reason=contributor-unregistered` — no profile here (another hive, or a
     relay that never registered, posted the PR): adopted
     `governor.labels.stage.adoption.after_unregistered` (default 15m) after
     the first nudge;
   - `reason=grace-elapsed` — the relay is online but the nudge went
     unanswered for `governor.labels.stage.contributor_grace_online` (default
     2h); and, on a hub that reports no presence at all, the nudge-time
     graces (`contributor_grace_online` 2h / `contributor_grace_offline` 15m
     after a comment-only nudge);
   A **fork** PR is adopted by any of these rules only when the hive can
   finish it on the fork's own branch (`mode=in-place`: the contributor
   allows maintainer edits and the base-sync touches no workflow file). A
   fork PR the hive cannot push to waits with its author at `072` (the
   nudge and its relay's queued `fix-pr` task). After the `072` dwell (24h)
   since the nudge on that head, or at once while the author's relay is
   away past the adoption clock, the hive takes it over onto
   `hive/adopt-<n>` through its ordinary supersede path when every guard
   holds: the fork allows maintainer edits, the PR's own diff publishes no
   `.github/workflows/` change, a diff fence it trips (a test deletion) is
   carried so the copy's merge stays a person's, and no sentinel alert,
   hold (a `hold`-class label, a configured hold or a `hive-pause/<id>`
   pause; a gate label `ready-for-review`/`decision-needed` counts only
   when a person applied it — the hive's own gate does not hold its
   takeover, which only opens a copy PR that still goes through review,
   and one whose events cannot be read keeps counting (the takeover is
   re-read every pass, so a failed read fails closed),
   [#29441](https://github.com/hivecommons/hive/issues/29441)) or
   reviewer hand-off to a person (or a red check only the fork guard explains) stands. A head that cannot be
   taken over parks at `085` as `adoption-stalled:fork-rehome-refused` with
   one note naming the guard, asking a maintainer to review it and bring it
   in or close it. When the hive can read why it also could not update the
   fork, the note names the one action as well: if the base changed a file under
   `.github/workflows/` since the branch was cut (GitHub refuses any App
   push to a fork that carries a workflow change, whatever the App is
   granted on the base repository), a person brings the branch up to date
   with **Update branch** or `gh pr update-branch` (or merges the base in
   locally when it conflicts); if the fork allows no maintainer edits, the
   author turns them on or pushes the fix (the note posts once per head and reason, retried on later sweeps until GitHub
   accepts it; an errored lane's weak 080 does not lift it). A new head from the author re-arms the normal path. An explicit
   owner-delegated adoption request is still recorded and parks at once.
   An author who **answered the review in writing** is not adopted
   automatically. When one of these rules comes due on a head the review
   swarm's verdict asks for changes on (exactly `changes_requested`; a
   `reject` is not held), that has not changed since the nudge, and the
   PR's author replied on the PR after the nudge (a comment, a review, or a
   comment in a review thread), the hive does not adopt: the PR moves to
   `085` with the reason `author-replied-after-nudge`, one entry comment
   says the author replied instead of pushing and that a maintainer
   decides, and the Decide card names the author and offers **Approve**
   (merge as is), **Give direction** and **Adopt now**. A `072` for red CI,
   a conflict or DCO adopts as before. When no verdict was noted on the
   pass (the contributor lane stops early on a conflict, or a restart
   drained it), the hive reads the head's verdict from the reviewer
   directly; only when there is none at all does a `072` whose own reason
   is the changes-requested one count, and with any other reason an author
   reply makes the adoption wait for a pass that has the verdict. The
   reply's words are not read, and only the author's own replies count
   (not a bot's, the hive's or another person's). The replies are read
   only when adoption is otherwise due: a reply found is kept for the head,
   and a "no reply" read is kept with its time, so a due adoption that
   keeps deferring re-reads the comments and review-thread comments only
   from the last read on, and the reviews at most every 10 minutes, except
   right before an adoption, when they are always read. The head stays at
   `085` whatever the lanes read on it until a person answers or the author
   pushes a new head, which ends the hold and restarts the clock as above.
   The hive's own merge of the base branch into the head (its update-branch)
   does not: the hold, and any approval of it, follow the PR onto that
   head. A direction lifts the hold: a maintainer's new GitHub
   change-request review on the head (one that was not already standing
   when the hive held it; on a PR the hive did not open and cannot send
   back, Give direction and `/hive decision <text>` point there — a
   clanker's PR, stamped `author/clanker` or unstamped and opened by a
   login that runs a registered relay whose contributor profile has proved
   it owns that login, records the direction instead and sends it back to
   the author's own hive, [#28341](https://github.com/hivecommons/hive/issues/28341)), or any other decision recorded on
   the head after the hold that is not an approval. The adoption clock is
   not restarted, so if the author's hive is still offline the hive adopts
   the PR on its next pass. An approval made after the hold by a trusted
   merger other than the PR's author (Approve on the dashboard, `/hive
   decision approve` counted from when it was typed, or a GitHub **Approve**
   review of the head, which the hive records on the hold when it reads it)
   answers the swarm's requested changes for that head only. A write
   collaborator who is not a trusted merger, a bot, and "Let hive decide"
   never answer it; while a person's change request stood when the head was
   held, only that person's own approval does. A recorded GitHub approval is
   checked against the PR's reviews each time they are read, and always by
   the contributor lane before it merges: once its author dismisses it (or
   their latest review is no longer an approval) it is dropped and the park
   returns. Every pass reads it the same way,
   whichever lane noted the verdict: the park lifts, the head reads as
   approved, and it goes on to the normal merge gates (CI, holds and the
   rest still apply), so it merges as is; the merge comment says the review
   asked for changes and who approved it as is. If a gate sends it back to
   `072` (red CI, a conflict, DCO), the adoption due there goes ahead as
   before. A head a person's change request stood on when it was held, a
   `reject`, and a head the hive has adopted are not cleared by an
   approval. Adopt now and an owner-delegated adoption request still adopt
   at once.
   - `reason=dco-rehome` (always `mode=supersede`) — not a fresh adoption
     but a second takeover: an in-place-adopted head stayed
     DCO-red with unsigned commits the hive cannot rewrite on the contributor
     branch (see the DCO paragraph below). The stage record's `adopt_reason`
     moves to `dco-rehome` as well.
   - `reason=signoff-rehome` (always `mode=supersede`) — an adopted head
     carries an App-signed fix that cannot survive a squash attributed to
     the contributor (`hive-signoff-attribution`). The lane still prefers
     a **merge commit** when its existing trusted-role and policy gates
     permit one. Otherwise it immediately opens an App-authored superseder:
     the same commits and sign-offs survive unchanged, but the squash is
     now attributed to the App. DCO and merge checks still apply. This also
     recovers heads parked by older builds (#13975).
   - `reason=push-rehome` — push access to an adopted contributor branch is
     no longer available; supersede immediately rather than wait on the
     offline contributor.
   - `reason=rebase-rehome` — `needs-rebase` / conflict work on a pushable
     adopted branch first reaches the normal fixer, which rebases onto the
     PR base and pushes to the actual fork with a head-bound lease,
     preserving authorship and sign-offs. If the head stays idle past the
     074 dwell, supersede in that sweep rather than escalate to 085. Each
     fixer attempt is routed once and gets
     `governor.labels.stage.adoption.rebase_attempt_timeout` (default 15m)
     to push, counted from the delivery of the first fixer kick that
     carries it (routing only lists the row for the fixer's next kick, so
     an attempt still waiting for that kick is not failed at that deadline;
     one no kick carries ends after 8× the timeout from routing); one
     with no push by then counts as failed and the next attempt is
     dispatched (the row reads "Rebase queued · attempt 1/2 · waiting for
     scanner 12m" meanwhile, until a worker is handed the attempt, then "Rebasing"). Once both attempts are spent the adoption
     supersedes at once instead of waiting out the dwell (#16023).
   - `reason=in-place-stalled` (always `mode=supersede`) — second takeover:
     an in-place-adopted head sat unchanged for the 074 dwell (3h) with CI
     idle (not pending) and the review swarm's latest verdict on it
     `changes_requested`. The in-place lane repairs CI only, so a green head
     with an open finding is never worked there; the superseding PR body
     names the carried-over finding and tells the fixer green CI alone is
     not done. The sweep re-evaluates existing 074 records every pass, so a
     record adopted before this rule existed converts too
     (hivecommons/hive#12858).
   - Stale-red recovery (no re-home): an in-place head red only from a
     since-fixed base/shared-CI flake — its failing check is green on the
     base tip — is updated from the base when behind, or has its failed
     jobs re-run when current, once per (head, base tip), before the dwell
     escalates it to 085 (hivecommons/hive#14500).
   **When hive adopts automatically.** One predicate —
   `automerge.AutoAdoption` — answers both "may the activity monitor offer
   Adopt / say when hive adopts" and "does this sweep adopt". Whenever the
   tracker would say `hive adopts it on the next sweep`, that sweep does it;
   no click is needed (owner rule, 2026-10-29 on hivecommons/hive#15565,
   #15566, #15609 and #15312: PRs by an offline clanker sat at 072 with
   "waiting on @author (offline 13m, 1 nudge)" until a person pressed
   Adopt, while the sweep's own clock ran from a later heartbeat). The hive
   adopts an `author/clanker` PR on its own when **all** of these hold:
   - the PR is at 072 with work its author's clanker is not doing: a
     conflict with the base, changes requested by the review swarm, a
     failing check — required, or an optional one the merge gate reads
     (`optional-check-failing:<name>`), DCO / sign-off, a diff the lane
     cannot read, or a fork the App cannot push to (`fork-not-editable`:
     hive cannot rebase it, so re-authoring on a hive branch is the only
     mover; the caption reads *fork not editable by hive*);
   - the author was nudged on **this** head and the head has not moved
     since — a clanker that is pushing is never adopted; a new head
     restarts the nudge and the clock;
   - the author is unavailable by the clock above: offline for
     `adoption.after_offline` (15m) counted from the later of the first
     nudge and the last heartbeat, where a heartbeat after the nudge
     ("acknowledged") buys **one** window at most — a relay that
     reconnects every few minutes without pushing no longer resets it;
     online but silent for `contributor_grace_online` (2h); unregistered
     for `adoption.after_unregistered` (15m). A `mode=queued` nudge (the
     task waits server-side) counts as offline, not online;
   - nothing holds it: no `hold` / `do-not-merge`, not person-authored, and
     `maintainer_policy` is `adopt` (the default), or the owner answered `ask` or left
     it unanswered for its whole wait.
   The adoption log line carries `trigger=automatic:<reason>`
   (`operator-forced` / `operator-requested` for the manual paths); the
   tracker's 072 pill reads `… — hive adopts it in 3m unless a new head
   lands` while the clock runs and `… — hive adopts it on the next sweep`
   once it has. **Adopt now** stays as the override for a clock that has
   not run out yet. Under `maintainer_policy: never` the engine has not
   read the author's repository permission yet at this point — it only
   does so once due — so the pill cannot promise that outcome for every
   author; it names the exception instead: `… unless the author maintains
   this repository` (hivecommons/hive#15692).
   A PR carrying `hold`, `do-not-merge` or `do-not-merge/hold` is never
   adopted (a human parked it; one log line, the stage stays 072).
   A PR whose diff trips the contributor lane's diff fences — it touches
   `.github/workflows/` or `.github/actions/`, the boundary guard's rule
   files (`.github/workflow-boundary.json`,
   `.github/scripts/workflow-boundary.py` and its two tests), or the
   pinned golden files under
   `src/pkg/workflowmodel/{conformance,hivedefault}/testdata/**`
   (`contributor-lane:workflow-path`), deletes a test file, or guts tests
   (`contributor-lane:tests-removed`) — IS adopted: adoption is not a
   merge. Refusing it (hivecommons/hive#12850) left exactly the PR the
   fence protects with nobody working it: red CI, `needs-rebase`, an absent
   author, and `adoption due but refused by diff fence` on every sweep
   (hivecommons/hive#13212). The fence's purpose is to stop a fenced diff
   being laundered into an App-authored PR the self-authored lane then
   merges unattended, so the hive adopts and carries the fence forward
   instead. It logs `adopting contributor PR despite diff fence; merge
   stays manual` with `fence=<reason>`, records the reason on the stage
   record (`adopt_diff_fence`), and the adoption comment ends with "The
   merge stays manual: …". What that means per mode:
   - **in place**: the PR stays contributor-authored and the contributor
     lane re-reads its diff on every pass, so the fix lane rebases and
     repairs CI on the PR's branch (074) and the green head lands at
     `stage/085-needs-decision` with "a maintainer must review and merge
     this PR manually" — the lane does not merge it unattended, and the 085
     note says the hive adopted it to repair CI and why it still will not
     merge it (for `workflow-path` with the owner-approval release on, the
     085 note instead asks for a trusted merger's approval on the current
     head, which releases the fence, [#14664](https://github.com/hivecommons/hive/issues/14664);
     with `auto_merge.contributor_lane.workflow_fence_scope:
     human_merge_paths`, an edit to a workflow file the repository does not
     list there is no merge fence, so the adoption comment does not say the
     merge stays manual and the lane merges the green head after review).
     Supersession still refuses every workflow edit, whatever the scope.
   - **supersede** (and the `dco-rehome`, `signoff-rehome` and
     `in-place-stalled` second takeovers): the App PR's body opens with
     `<!-- hive:carried-fence reason=<contributor-lane:…> from=#<n> -->`
     and a **Merge stays manual** paragraph. Every App merge lane
     (self-authored, trusted-author, `hive-merge`-queued) refuses a PR
     carrying that marker once it is green, with the carried
     `contributor-lane:*` reason, so it routes to 085 like a contributor PR
     with the same diff; `/hive approve` says so too. The marker records
     what the superseded PR's diff did, so the lanes re-check the carried
     reason against the superseding PR's own current diff on every head
     ([#19537](https://github.com/hivecommons/hive/issues/19537)):
     `workflow-path` holds only while a changed file (or a renamed file's
     previous path) is under `.github/workflows/` or `.github/actions/`,
     is a boundary-guard rule file (`.github/workflow-boundary.json`,
     `.github/scripts/workflow-boundary.py` or one of its two tests), or
     is a pinned golden file under
     `src/pkg/workflowmodel/{conformance,hivedefault}/testdata/**`, and
     `tests-removed` only while the diff still trips the tests-removed
     check. A reason the head no longer trips is dropped for that head
     (logged once per head as `carried diff fence dropped`) and the PR
     goes through the other gates; a later head that trips it again is
     fenced again, and an unreadable or incomplete file list keeps the
     fence. The hive's own pushes to the superseding branch do not lift it,
     and the lanes read every marker in the body, so an unrecognized marker
     placed ahead of the real one does not lift it either. A second takeover
     no longer releases the adoption back to 072 over the fence.
   Only a verdict the fence could not reach still defers adoption, with no
   attempt recorded, so the next sweep re-reads: the fence reads the PR
   itself and judges only the head the lane recorded, so a head that moved
   in between (`head-changed-since-eval`), a file list shorter than
   GitHub's `changed_files` count (`contributor-lane:files-evidence`) or a
   files-API error all wait for the next sweep. The same deferrals apply
   to the `dco-rehome` takeover, which keeps the adoption meanwhile.
   How the hive takes over depends on whether it can push to the PR's own
   branch (`governor.labels.stage.adoption.in_place`, default `true`):
   - **in place** (`mode=in-place`) — the head is in the base repo, or the
     fork allows edits by maintainers (`maintainer_can_modify`, resolved with
     one `GET pulls/N` at adoption time). If the base changed a file under
     `.github/workflows/` since the PR's merge-base, a head in the base repo
     stays in place only when the fixer that rebases and fixes adopted heads
     (`scanner`) can push workflow files itself: its token tier (trusted or
     merger) asks for the Workflows permission and the App installation
     grants `workflows: write`. A fork head stays in place across such a
     change only when its fix needs no base sync: the repository does not
     require a current base, GitHub reads the PR as mergeable (known, not
     `dirty` or `behind`), no conflict or red check is reported on the head,
     and the PR's own diff leaves `.github/workflows/` alone; the fixer then
     pushes on top of the existing head without syncing the base
     (hivecommons/hive#22751). Otherwise it is not adopted (see above). The same
     check decides whether a DCO-red adopted head is repaired in place or
     re-homed. The hive posts ONE
     `<!-- hive:adopted by=<hive-id> reason=<r> mode=in-place head=<sha> -->`
     comment, moves the PR to `stage/074-adopted-by-hive` and files it in
     `ci-failing.json` as its own (`"adopted": true`, `reachable_action:
     push`, conflicted rows included — ordinarily only hive-authored
     conflict PRs are listed) so the scanner's FIX-BEFORE-NEW kick rebases
     and fixes CI **on the PR's branch**. A red row is logged as
     `adopted PR routed to fixer` once per red episode (its head plus its
     set of failing checks), not on every sweep. Once the adoption parks at
     085 `adoption-stalled:<reason>` on that head, the row leaves
     `ci-failing.json` (one `fix-ci not routed` line names the reason)
     until the head moves or the escalation is released.
     No superseding PR, no `hive/adopt-<n>`
     branch — with one exception, the DCO re-home described below, which
     converts the in-place adoption into a supersession. The hive's own
     pushes keep the adoption and the stage stays
     074 whatever CI or the review swarm say of them — pending, green,
     approved or red again — until the merge gate (080/085/090/100) takes
     the head (hivecommons/hive#12736). The hive owns that head: when it is
     green, reviewer-approved, DCO-clean and soaked, the contributor lane
     admits it under the hive's own authority
     (`contributor-lane:adopted-by-hive`, `governor.labels.stage.adoption.auto_merge`,
     default `true`) without the original author's trust tier, so 074 moves
     to 095/097 and merges instead of parking on a maintainer `/lgtm`.
     Each hive push is first checked against the PR's own change
     (`automerge_adoption_intent.go`): the PR's diff against its base
     (three-dot, so a merge of the base is not counted) must still carry at
     least half of the lines the PR changed at the contributor's head the
     adoption started from (`adopted_intent_head`; older records fall back to
     the adopted head). Every push is judged against that head, so a push on
     top of a refused one is refused too, and a chain of pushes cannot erode
     the change below half. A push that undoes more is refused: the PR goes
     to `stage/085-needs-decision` with reason `adoption-fixer-reverts-pr`
     and one "Fixing CI would undo this PR's change" note per head, and the
     contributor lane will not merge that head; stale-red recovery may re-run
     its CI but never releases the refusal (projectbluefin/utah#1091: the
     fixer re-added the 25 entries the PR removed). One exception: when the
     hive adopted the PR for the review swarm's requested changes with CI
     not red (`adopted_for_review`), the review may have asked for part of
     the change to go, so a refused push is taken once the reviewer's
     verdict on that exact head is approve. The approve is read on every
     sweep, so a park posted before the verdict arrived is released then,
     with no second note (projectbluefin/utah-packages#943: the review asked
     for both wontfix entries to stay pending, and the hive's push did
     that). Any other verdict keeps the park, and an adoption for red CI
     never takes this path, approve or not. Until the check has
     passed, the lane refuses the head as
     `contributor-lane:adoption-intent-pending`, and the relay rewrites an
     agent's `hive/awaiting-ci: … sweep will merge when green` note on a hive
     push (recorded, or App-linked on GitHub) to say the check comes first;
     an author's push keeps the note as written. A diff of 300 files or more
     is not judged. A later head keeps that ownership
     only when the commit's GitHub-linked author/committer is the App bot
     (the stage store remembers SHAs that already passed that check; it is
     not a separate evidence source)
     (`governor.labels.stage.adoption.strict_attribution`, default `true`).
     Hive launches push-capable App-authored agents with the App bot noreply
     email (`<bot user id>+<slug>[bot]@users.noreply.github.com`, resolved via
     `GET /users/<slug>[bot]` — the bot's user id, not the App id) as their
     git author/committer address, so normal fixer commits link
     to the App while the commit name/sign-off still show the lane. Commit
     author or committer **names/emails** that are not GitHub-linked are not
     trusted, because a contributor can forge them. On the first deploy (or
     old sessions) before any hive-push evidence has ever been recorded for
     the repo, the reconciler logs a warning and keeps ownership rather than
     reintroducing the yield loop; after evidence exists, a head without this
     hive-controlled evidence means the contributor is back: the hive yields — ONE
     `<!-- hive:adoption-yield head=<sha> -->` note, the adoption is forgotten
     and the PR is back on the ordinary 072 flow (a fresh nudge for the new
     head; it may be adopted again under the same rules). The exception is a
     head pushed by someone other than the author who may take the PR over:
     the GitHub-linked committer (or the author, when the committer is
     `web-flow` or unlinked) is an App bot, or a person whose repository
     permission is write, maintain or admin. That is a maintainer takeover,
     not the contributor returning: the adoption stands on the new head, no
     yield note and no nudge to the author. A read-only third party's push
     yields as above; an unreadable permission keeps the adoption and re-reads
     on the next sweep.
     A review verdict of `changes_requested` on an in-place adoption is the
     hive's work: the review-fix dispatcher may push signed fixer commits to
     that adopted branch and keeps the PR in the fixer's work list every cycle
     until a new head lands. If the bounded fix-attempt cap is exhausted (the
     dispatcher's `fix-attempts-exhausted`) and no fix is running, the PR
     moves from 074 to 085 with reason `fixer-exhausted:<N>` and the
     decision comment, and is never re-authored; the head's verdict becomes
     `requires_human` ("fix cycle cap reached (6/6)"), so a maintainer's
     approval of the head releases it. The park keeps that one reason and
     one note past the 074 dwell: the generic `adoption-stalled:<lane
     reason>` escalation below does not replace it (a specific blocker such
     as a refused fork re-home still does). When no
     such fix lands for the 074 dwell the adoption converts to a supersession
     (`reason=in-place-stalled`, above) rather than sitting silently.
     **Stalled adoption → 085.** Whatever the mode, an adopted PR the hive
     owns on paper but nobody is working — the head unchanged for the 074
     dwell with CI idle and no re-home applicable, or a supersession whose
     `hive/adopt-<n>` push or PR create failed — moves to
     `stage/085-needs-decision` with lane reason
     `adoption-stalled:<lane reason>` (e.g.
     `adoption-stalled:reviewer-verdict:changes_requested`,
     `adoption-stalled:check-failing:unit`,
     `adoption-stalled:supersede-failed:dco-rehome`,
     `adoption-stalled:rebase-failed-twice` when the hive's copy still
     conflicts after the fixer's two rebase-resolve attempts) and ONE
     `<!-- hive:adoption-stalled head=<sha> reason=<r> -->` comment naming
     the exact blocker (the verdict and its summaries, the red check, or the
     failed re-home). The dwell is measured from the head, not the adoption:
     each hive push restarts the clock, and a record written before the head
     clock existed starts it at the first sweep that sees it rather than
     reading days back to the original adoption (hivecommons/hive#13040). A
     red **optional** check alone (`optional-check-failing:<name>`) is not
     the reason where the hive merges: the lane merges past it, so there is
     nothing for a person to decide and the PR stays 074. On a repo whose
     auto-merge is off (the lane only observes, `repo-auto-merge-disabled`)
     a person merges, so it counts like any other red check and the note
     says the check is optional (projectbluefin/actions#752). The escalation holds only while
     its reason holds — the sweep re-evaluates it every pass and when the
     blocker clears (CI re-runs, the check goes green, a verdict lands) the
     PR returns to 074 and the lane carries on. A weak opinion is not such
     a release: a lane that errored on an approved head (080 at role rank)
     leaves the escalation at 085 for that pass instead of flipping the PR
     085 → 080 → 085. The comment is posted once per (head, reason): the
     same blocker flapping back stays silent, a different blocker on the
     same head (a check failure, then the hive's own sign-off attribution)
     gets its own note, and a post GitHub refuses is not counted, so the
     next sweep retries it until it lands. A hive push to a new head starts
     over. A pending `tide` or missing `lgtm` is never the reason —
     the lane has not admitted the head; the comment says so.
   - **supersede** (`mode=supersede`) — the fork forbids maintainer edits,
     `in_place: false`, the base-sync of a head in the base repo carries a
     `.github/workflows/` change the hive cannot push (no `workflows: write`
     grant, the fixer's token cannot push workflows, or the head...base
     compare failed), or the adopted head has
     unsigned commits (`no-dco`) that the hive cannot repair by amending the
     contributor branch:
   - pushes `hive/adopt-<n>` in the base repo at the contributor's head SHA
     (the fork's commits, authorship and `Signed-off-by` preserved byte for
     byte — "sign-off survives the squash");
   - opens an App PR from it against the same base, titled like the original,
     whose body starts `Supersedes #N (adopted after CI went red and the
     contributor was unavailable; original commits by @author preserved)`,
     carries the original's `Closes/Fixes/Resolves` lines and instructs the
     fix agent to rebase on the base and fix CI **on that branch** without
     opening another PR;
   - **close-first** (`governor.labels.stage.adoption.supersede.close_first`,
     default on; hivecommons/hive#15135 — the operator saw two active PRs
     for one issue, #15029 and its copy #15123, and had not asked for
     either): in the same pass, right after the copy opens, posts ONE
     `<!-- hive:adopted by=<hive-id> reason=<r> mode=supersede
     superseded_by=M head=<sha> close_first=true -->` comment reading
     "Superseded by hive: re-authored as #M with the same commits and
     sign-off because <the author's clanker is offline / an operator asked
     for it / an operator (@login) asked for it with Adopt now / CI stayed
     red and the author was unavailable>. This PR is closed; if #M fails,
     hive reopens it.", applies `hive/superseded`, and
     **closes the original**. The order is push branch → open copy → note →
     label → close, never with a sweep between, so the note names the copy
     and the Activity Monitor never shows the original as active once the
     copy exists: the stage record is superseded (no row, no chevron, no
     needs-human) and the copy is the one PR for the issue. A close GitHub
     refuses (403/404) leaves the original open with the note, superseded
     all the same. The note, label and close are unsolicited writes on a
     contributor's PR, so the pass first asks the write-back gate as kind
     `contributor_adopt` (default L6 + opt-in label; see the write-back
     table in
     [operator-reference.md](../operator-reference.md#what-hive-writes-to-github-and-when)):
     refused, nothing is written. A policy refusal leaves the original open
     on the keep-open path below until the copy merges. A content-layer
     hold (burst, duplicate, rate cap) is retried on a later copy poll
     while the copy is open, unless the original has since gained commits
     the copy does not carry or a hold label. A clanker- or
     hive-authored original does not need the label: the gate admits its
     close as `superseded-agent-pr` by policy
     (`governor.labels.stage.adoption.close_superseded`, `on_adopt` by
     default, `on_merge` to keep it open until the copy merges), because
     the copy carries the same commits and sign-off, without message lines
     that credit an AI tool (hivecommons/hive#15526). An original whose fix no
     worker may push is not closed first: it stays open until the copy merges
     ([simple-workflow.md](../simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on)). `close_first: false` restores the keep-open behaviour
     below: the note has no `close_first` field, the original moves to
     `stage/074-adopted-by-hive` (its linked issue mirrors the stage) and
     closes only when the copy merges. The hub drops the PR from the
     contributor's fix queue in every mode.
   - **Reopen on failure** (close-first only). The hive polls the copy from
     the stage store at most every 10 minutes (a closed original is in no
     lane's listing). Copy merged → done. Copy closed unmerged, or its
     required checks red at **two** distinct copy heads (the fixer's one
     repair push did not take; the same loop cap as the rebase/adoption
     guard) → the original is **reopened**, gets ONE
     `<!-- hive:adoption-copy-failed superseded_by=M head=<sha> why=copy-closed|copy-red-twice -->`
     note ("Hive's copy #M failed (<why>); reopening this PR; needs a
     person"), loses `hive/superseded`, and parks at `stage/085` with reason
     `adoption-copy-failed` (tracker word "Adopted → #M (copy failed) ·
     reopened, needs a person"; the park holds until a person acts, an
     `adoption/supersede` request re-runs the takeover from the same head).
     **Ping-pong guard:** one reopen per original per 24h — a second failed
     copy inside the window leaves the original closed with a `held=true`
     note saying so. The reopen, its note and the label removal also go
     through the `contributor_adopt` write-back gate: refused, nothing is
     written and the record stays due its next poll, so a lifted repo pause
     lands the reopen; a policy change after the close is warned in the log
     and leaves the hive-closed original shut until a person reopens it.
     The orphan recovery below never runs for a close-first
     original (its copy being closed is a failure, not an orphan); the
     `hive:adoption-copy-failed` note is a settled marker, so the marker scan
     never re-adopts a reopened original on its own.
   The superseding PR is App-authored and red with the same failures, so the
   existing machinery takes over: it lands in `ci-failing.json` and the
   scanner's FIX-BEFORE-NEW kick (the route every red hive-authored PR takes,
   [hive-merge.md](../hive-merge.md#stage-labels)) rebases and fixes it on
   `hive/adopt-<n>`; it then runs the normal `050 → 100` path, while the
   original stays 074 at the adopted head whatever its own CI says. The only
   second takeover is the DCO re-home of an in-place adoption (below); a
   superseded PR is never re-homed again. One adoption attempt per
   contributor head, whatever the outcome — the DCO re-home likewise records
   its attempt before touching GitHub, so a failed `hive/adopt-<n>` push is
   not retried on the next sweep. While in 074 (keep-open mode,
   `close_first: false`) the hive polls the superseder at most
   every 10 minutes: merged → one `<!-- hive:adopted-merged -->` note and the
   original is closed; closed unmerged → the adoption is **orphaned** and the
   hive recovers it rather than leaving the original parked
   (hivecommons/hive#15052, where the duplicate-fix sweep closed the hive's
   copy and the original sat at 085 with "Let hive decide" answering "no
   change"):
   - **Re-adopt.** The hive logs `stage labels: adoption orphaned,
     re-adopting` (old and new numbers), opens a fresh hive-authored copy
     from the same contributor head and posts a new `hive:adopted … mode=supersede
     superseded_by=<new>` marker; the original stays 074 and the tracker reads
     "Adopted → #old (closed) · recovering" until the new copy is on record,
     then "Adopted → #new".
   - **Revert.** If the head moved (or the original merged meanwhile) or the
     fresh copy could not be opened, the adoption is cleared and the original
     returns to its pre-adoption stage with one
     `<!-- hive:adoption-reverted head=<sha> superseded_by=<old> why=head-moved|readopt-failed -->`
     comment that says in plain words why.
   - **Loop guard.** If the re-adopted copy is itself closed unmerged within
     an hour of the first orphan, the hive stops opening copies: it posts
     `<!-- hive:adoption-child-closed-twice -->`, parks the original at
     `stage/085-needs-decision` with reason `adoption-child-closed-twice`, and
     the tracker shows "Adopted → #N (closed twice) · needs a person". Reopen
     the last copy, give direction, or close the original; the park is not
     escalated or re-adopted by the hive.
   - **Marker scan.** A hive restarted (or rolled) after the orphan happened
     has no adoption on record, so once per head a PR at 085 wearing
     `author/clanker` has its comments scanned for the last unsettled
     `hive:adopted … mode=supersede` marker; a merged copy closes the
     original the standard way, a closed one takes the recovery above, an
     open one is restored to the record. *Let hive decide* on such a PR does
     the same recovery instead of answering "no change" — its outcome reads
     "Re-adopting: hive's earlier copy #N was closed by mistake; opening a
     fresh copy" (or, past the loop guard, a recommendation to a person).
   If a person merges the original instead, the self-authored lane closes
   the `hive/adopt-<n>` PR with one `<!-- hive:adoption-original-merged -->`
   note when the original merged at the adoption PR's own head (checked at
   most every 10 minutes); an adoption PR carrying extra hive commits stays
   open for a person.
   If an adopted head is DCO-red, an empty signed commit is never enough.
   "Hive-authored" is decided the same way as head attribution above: an
   unsigned commit is the hive's own only when GitHub links its author or
   committer to the App bot, or its author to one of the hive's identities
   (`project.ai_author`); git author/committer names — even a lane-looking
   `<lane>@<HIVE_GIT_BOT_EMAIL_DOMAIN>` address — never count on their own.
   GitHub derives that login linkage from the commit email and agents push
   unsigned commits, so it is not proof of origin: anyone who can push to a
   base-repo branch can author a commit as `project.ai_author` and have it
   re-signed. Only collaborators with push access reach the in-place path,
   so the hive trusts them not to do that
   ([#16702](https://github.com/hivecommons/hive/issues/16702)). The stage
   pass caches that split with the commit check (`dco_unsigned_hive`), so
   the decision does not depend on which labels the PR currently carries; a
   split cached before hive identities counted is read again once
   (`dco_split_hive_identity`). When every unsigned commit is the hive's
   and the head lives in the **base repo**, an in-place
   adoption stays in place and the stage engine itself re-signs the branch
   once per head (`reason=dco-rehomed`): it replays the PR's commits through
   the git-data API, keeping each author, message, tree and parents (merge
   commits from a base sync included) and appending the App's
   `Signed-off-by`, then force-updates the ref only if it still points at the
   observed head. The engine's installation token cannot rewrite a fork
   branch, so a fork head — even one whose only unsigned commits are the
   hive's own — and any head with a contributor-authored or unknown unsigned
   commit converts to `mode=supersede` (`reason=dco-rehome`): the hive
   pushes `hive/adopt-<n>` at the head with the same re-signed replay
   (falling back to the unsigned head only when the replay cannot be
   built), opens the superseding PR and the fix agent re-homes the diff onto
   that hive-owned branch from the base: cherry-pick each original commit
   with `git cherry-pick -s`, or squash with `git commit --author=<original
   author> -s`, preserving authorship/credits while adding the hive
   submitter sign-off ([#14666](https://github.com/hivecommons/hive/issues/14666)). The replacement PR keeps the
   original title, starts with `Supersedes #N`, carries the original
   `Fixes/Closes/Resolves` target (including `Hive-Run: owner/repo#NN` as
   `Fixes #NN`), and the original PR is commented and closed so it does not
   sit forever on a DCO-required branch rule.
4. A new head from the author at any point before adoption re-arms the nudge
   (grace restarts) or, if green, returns the PR to the normal `050 → 100`
   path; no adoption. After a superseding adoption the author can still push
   a new head on the original and say so on the superseder; after an
   in-place adoption their push makes the hive yield (above).
   A relay's `pending_rework_prs` on `/api/contribute/fleet` marks a nudged
   PR whose relay connection is stale `adopting (contributor offline)`; once
   the PR is in 074 it is the hive's and leaves that relay's list. (The
   contributor card shows only the count and a pointer to the Rework queue
   card, #25450.)
5. Backpressure — the per-relay-connection fix budget. Capacity = the
   relay's advertised `max_parallel_fixes` (fix sub-sessions beside the
   primary), clamped by `contribute.max_parallel_fixes` (default 2); an
   unadvertised relay has capacity 1 (preempt mode). At most that many
   `fix-pr` tasks are in flight per relay connection — a contributor running
   several relays can hold that many on each
   (hivecommons/hive#25905); the rest wait in a per-contributor FIFO
   (oldest PR first, a human changes-requested before CI-red) carrying stage
   072 and the GitHub comment only. Preempt mode allows ONE preemption at a
   time and never preempts again until the parked task has resumed and run
   for `contribute.min_focus_window` (default 30m). Failures with the same
   cause (same failing check + error signature) are coalesced into one task
   listing every affected PR. A queued PR whose adoption grace expires goes
   to 074 instead of interrupting — the hive absorbs the overflow, not the
   human. Queue depth / in-flight is exposed as `fix_queue` on the
   contributor profile API and on the contribute page; the hub logs one line
   per enqueue/dequeue (`fixqueue: … event=…`).
6. Governing rule of the contributor fix scheduler, verbatim from the
   operator: **"contributors should clean up their mess before taking on new
   stuff."** Every ordering decision — task boundary, dequeue, a new-issue
   claim via the relay or the contribute page — checks the contributor's
   red-PR queue first: queued `fix-pr` tasks are handed out oldest first
   (even to a relay that advertises no fix-pr support, as an ordinary task)
   and a fresh issue is served only when that queue is empty. The contribute
   page shows "You have N PRs to fix first" and offers those PRs before new
   issues. Preemption of in-progress work still obeys the single-preempt +
   focus-window rule; this ordering applies at task-boundary time.
7. Capacity ≥ 2: fixes are dispatched immediately as parallel sub-sessions,
   up to the advertised count so the primary session keeps going and is
   never preempted; further failures queue, and each completed fix session
   (`task_complete` for the fix's `task_id`) frees a slot that is refilled
   automatically with the next queued `fix-pr`. A `task_failed` requeues the
   fix with backoff instead (three attempts, then the re-nudge / adoption
   path; see [contributor-relay.md § fix-pr tasks](../contributor-relay.md#fix-pr-tasks)).

All seven steps ship with the stage engine and the contribute hub
(hivecommons/hive#12436).

### Abandoned contributor PRs: the idle clock

A contributor PR the hive cannot move ends in one of two parks:
`071-needs-author` (the author has to act) or `085-needs-decision` with an
`adoption-stalled:` reason (the hive adopted it but has nothing it can push:
a fork with workflow files, or a red check it cannot fix). The hive posts
one note there and, before this, nothing else ever happened.

`governor.labels.stage.abandon_after` (a Go duration; unset or `0` is off,
the default) turns on an idle clock for those two parks, on contributor PRs
only. A maintainer's PR and the hive's own PRs are never flagged or closed.
A maintainer is one of this hive's owners (`dashboard.authorized_users`;
the trusted-author and merger authorizers admit only people on that list),
an author with an `OWNER` / `MEMBER` / `COLLABORATOR` association, or a
trusted bot (`auto_merge.trusted_bot_authors`). Once a PR's author has been
seen as a maintainer, the record remembers it, so a later pass that misses
the signal cannot flag it.

A **trusted contributor** is an author the hive trusts only through the
contributor tier (`role/trusted` on the PR, or a registry tier listed in
`auto_merge.contributor_lane.require_tiers`), with none of the maintainer
signals above. Their PRs get their own, longer
threshold, `governor.labels.stage.abandon_after_trusted` (a Go duration;
unset or `0`, the default, never flags them, as before). It works only
while `abandon_after` is set and is never shorter than it: Settings →
Labels and the admin MCP refuse a shorter value, and a shorter one written
in the YAML reads as `abandon_after`. Past it, a trusted contributor's PR
takes the same path as any contributor's (flag, then in a listed repository
notice, grace and close), and its row says "(trusted contributor timer)".
Before it flags, warns or closes such a PR, the hive reads the author's
permission on the repository (cached for ten minutes). An author whose
`permission` or `role_name` is `write`, `maintain` or `admin` can push to
the repository, so the PR is marked as a maintainer's and never flagged; an
author with `read`, `triage` or no access stays on the timer. This catches
a PR rebuilt from the forge-state cache, which carries no author
association. If the read fails, nothing is flagged, warned or closed that
pass, and the next pass reads again. The read is only made once the
trusted threshold has passed. (Adoption's own maintainer check is
unchanged: it counts `admin` and `maintain` only.)
The record remembers a trusted contributor too, so a pass whose role falls
back to untrusted does not move the PR to the shorter `abandon_after`. An
author later seen as a maintainer leaves the clock for good: the flag and
any countdown are cleared. Records written before `abandon_after_trusted`
existed carry one "seen as trusted" mark for both kinds. On the next pass
with a clock on, the hive checks the maintainer signals before it picks a
threshold, so a maintainer's record is re-marked first and never flagged; a
maintainer the signals miss is caught by the permission read above. The
hive's own PRs get the same lasting mark.
**Idle since** is the later of two times:

1. **The last outside activity.** That is a head push the hive did not
   make, a new comment, or a new review by a person. This is the clock's own
   anchor. Unlike `stage/stalled`'s `LastActivityAt`, it ignores verdict, CI
   and label changes, which flip on every `085 ↔ 074` hop. Comments other
   hive processes post, such as the review swarm's, are counted as comments,
   so they can restart the clock (late, never early). The anchor is kept
   only while the clock runs for the PR; after the setting was off (or the
   PR was not eligible) it is re-seeded from `LastActivityAt`, so a push or
   comment made meanwhile is not lost.
2. **The start of the current park run.** An `085 ↔ 074` flap (the adoption
   retried and stalled again) is one run, so it does not restart the clock.

For 085, only adoption-stalled visits count toward the run. An earlier 085
for another decision (a reviewer's `requires_human`, a sentinel alert) does
not start it. When the reason of the current 085 visit changed after the
visit began — it began as another decision, went to another decision and
back, or its blocker changed — the run starts at that last change.

The hive's own comments and its stage-label writes never move the clock.

When a PR has been idle for `abandon_after` (`abandon_after_trusted` for a
trusted contributor's), its stage record gets an
**abandoned flag**. Nothing else about the PR changes: the stage stays 071 or
085 (no new stage, no 071 → 085 move), the stage label and the recorded
reason stay as they were, and the `adoption-stalled:` prefix keeps meaning
what it meant. What the flag changes:

- the dashboard row reads `abandoned 9d: <the original blocker>` (the blocker
  is the reason without its `adoption-stalled:` prefix) and its caption leads
  with "Stale: close or take over";
- the inbox puts it in its own `CLOSE` group, ownership reason
  `abandoned_recommended_close` (the `review_queue` MCP's `to_close` count);
- the delegate ("Let hive decide") answers it with the recommend-only rule
  `abandoned-stale`: close it as stale or have a person take it over. It
  never closes or adopts anything itself;
- an issue the PR locks shows the withheld reason `covering_pr_stalled` (see
  [contributor-relay.md](../contributor-relay.md)). The issue stays locked.

Outside activity of the kind listed above clears the flag and restarts the
clock. So does raising `abandon_after` past how long the PR has been idle.
A flagged PR that goes back to 074 (the hive retried the adoption) keeps its
flag and any pending notice, so a flap never posts a second warning. The flag needs no extra GitHub reads in the
common case. One exception: a PR can cross the threshold on a sweep that did
not fetch its comment and review counts. Then the hive reads once, usually
two calls (issue comments since the clock started, paged up to ten pages so
a crowd of bot comments cannot hide a reply, and the PR's reviews), so that
a reply the counts missed is not taken for silence. Only the App and other
bots are left out of that read; a `project.ai_author` login counts, since it
may be a person. A failed read is
retried after an hour, never every sweep.

**Closing (opt-in per repository).** `governor.labels.stage.abandon_close_repos`
(default empty) lists the repositories where the hive may close an abandoned
PR. It works only at ACMM L6 (Autonomous), like
`supersession_sweep.close_contributor_prs`. In a listed repository the
hive:

1. posts one polite notice (`<!-- hive:stage-abandoned-notice -->`) saying the
   PR will be closed as stale unless someone comments or pushes;
2. waits 24 hours (`config.AbandonCloseGrace`, the supersession sweep's
   default grace);
3. reads the PR's comments and reviews once more, then closes it and posts a
   comment (`<!-- hive:stage-abandoned-close -->`) that ends "Reopen if that's
   wrong". It closes only when no one but the hive has acted since the notice,
   the PR carries no hold label, and it has no `hive/keep-open` label. The
   close comes first and the comment after it, so a close GitHub refuses
   posts nothing; the retry waits an hour.

Any activity after the notice cancels the close and clears the flag. A hold
label or `hive/keep-open` added after the notice cancels the countdown too:
once it is removed the hive posts a fresh notice and waits a full grace
again. Both
writes go through the write-back gate under the supersession kinds
(`supersession_notice`, `supersession_close`). Human-merge paths
(`auto_merge.human_merge_paths`) gate merges, not closes, so they do not apply.

### A person's idle PR: the opt-in takeover timer

The hive never takes over a person's PR on its own
([#15202](https://github.com/hivecommons/hive/issues/15202)). A person's PR
is one labelled `author/human`, or one whose author is one of this hive's
owners (`dashboard.authorized_users`), even when the owner's own agent wrote
it. It waits at `071-needs-author` or `072-returned-to-contributor` until its
author pushes or an operator presses **Adopt now**. "Let hive decide" never
adopts one either (`RefusalAdoptPersonAuthored`).

An owner can switch on a timed exception, per repository
([#19395](https://github.com/hivecommons/hive/issues/19395)). All four
settings sit under `governor.labels.stage.adoption`:

| Setting              | Default     | What it does                                                                                                |
| -------------------- | ----------- | ----------------------------------------------------------------------------------------------------------- |
| `person_after`       | `7d`        | How long a person's sent-back PR may sit idle before the hive posts a takeover notice, in a listed repository and at ACMM L6. An explicit `0` turns the timer off. |
| `person_grace`       | `24h`       | How long the hive waits after the notice before it takes the PR over. `0`, empty or invalid means `24h`.    |
| `person_repos`       | empty       | Repositories where the timer applies to owners' agent-written PRs (not labelled `author/human`).            |
| `person_human_repos` | empty       | Repositories where the timer applies to hand-written `author/human` PRs, an owner's or anyone else's.       |

Both lists take `owner/repo` or a bare repository name, matched without
regard to case. The two lists are separate switches: an owner's offline agent
is close to the contributor-offline case, a person's own PR is not. The timer
works only at ACMM L6 (Autonomous), the level the abandoned-PR close needs,
because it acts on a person's PR with no operator click. With
`person_after: 0`, nothing changes; unset uses the `7d` default.

The hive takes over a PR only when **all** of these hold:

1. It is at 071 or 072 in a repository listed for its kind, and adoption is
   on (`governor.labels.stage.adoption.enabled`).
2. It has been idle for `person_after`. This is the same idle clock as
   [`abandon_after`](#abandoned-contributor-prs-the-idle-clock): a head push
   the hive did not make, a new comment or a new review by anyone but the
   hive restarts it. The hive's own comments, label writes and CI results do
   not. Leaving 071 / 072 ends the run; coming back starts a new one.
3. Nothing says stop: no `hold`, `do-not-merge`, `needs-human` or
   `hive/keep-open` label. The head is not on a fork: a fork head takes the
   fork takeover route (the `072` dwell, with its guards) instead of this
   timer, so the timer never promises a takeover it cannot make. No operator's Adopt now or reroute
   to another clanker is pending.
4. It is work the hive can do. The PR was sent back for a merge conflict, a
   failed check, or a change request from the review swarm or a review bot.
   A change request from a person (any reviewer who is not a bot and not the
   hive) means a person is engaged, so the hive keeps waiting for the
   author. So does a maintainer's `/hive decision`, a reviewer's question for
   the author, a missing sign-off, and anything parked at 085.

Then the hive:

1. reads the PR's comments and reviews once, and posts one notice
   (`<!-- hive:person-takeover-notice -->`) saying it will take the PR over
   after `person_grace` unless someone pushes, comments or reviews, or adds
   `hold`;
2. waits `person_grace`;
3. reads the comments and reviews again, and hands the PR to the same path as
   an operator's **Adopt now**: the forced-adoption mark on the stage record,
   recorded by the timer (`AdoptForcedBy` `hive:person-timer`) instead of an
   operator's login. The adoption is a hive copy (supersession) that keeps the
   author's commits and sign-off, exactly as Adopt now makes it. A person's original is closed
   only under the existing rule for human originals: when the copy merges, or
   earlier with the write-back opt-in label.

Any push, comment or review after the notice cancels the countdown, and the
idle clock starts again from it. A stop label added during the grace cancels
it too; once the label is gone the hive posts a fresh notice and waits a full
grace. The notice goes through the write-back gate under its own kind,
`person_takeover_notice`. With no `writeback.kinds.person_takeover_notice`
of its own, that kind follows `supersession_notice` (the default L5 with the
opt-in label, or whatever an operator set there), so below write-back `full`
mode a PR without the opt-in label gets no notice and is never taken over.
To let the timer work on unlabelled PRs without opening every supersession,
stack-landed and abandoned-PR notice, lift the label for this kind alone:

```yaml
writeback:
  kinds:
    person_takeover_notice:
      require_label: false
```

Fields set there win over `supersession_notice`'s, one by one; fields left
out still follow it. The gate is asked before any read, and a refusal is
retried an hour later. It is asked again when the grace runs out, before the
fresh read: if it no longer allows the kind (the policy changed, the
repository was paused or set to another mode), the countdown is withdrawn
and nothing is taken over; once it allows the kind again the hive posts a
fresh notice and waits a full grace.
`adoption.supersede.close_first` does not apply to the timer's copy: the
person's original stays open until the copy merges. A PR whose diff touches
workflow files is refused at the takeover like any Adopt now, and goes to 085.

The record shows it was the timer: the adoption reason is `person-timer`, not
`operator-forced`; the adoption comment's marker reads `by=<hive id>
reason=person-timer`; the log lines carry `trigger=person-timer`; and the
record keeps `person_takeover_at`. Everything an operator's Adopt now
bypasses (presence, the nudge grace, `maintainer_policy`), the timer bypasses
too, once its own conditions held. On the dashboard, a 071 / 072 row the timer
applies to says when the hive will take the PR over instead of "the hive
never rewrites a person's PR".

Dashboard: Settings → Labels, next to `abandon_after`. Admin MCP:
`governor.stage_labels` (`person_after`, `person_grace`, `person_repos`,
`person_human_repos`).

### Supersession: closed issue, another merged PR

When the supersession sweep finds an open PR whose closing claim (`Closes
#N`) names an issue a *different* merged PR #M already closed, who decides
depends on the author facet and on whether the PR adds anything #M did not
(`src/pkg/github/pr_supersession_sweep.go`, `pr_supersession_resolve.go`):

| PR | Files ⊆ #M's files | Files #M did not touch |
|---|---|---|
| `author/hive` at the repo's L6 level in force | closed with `hive/superseded` | **self-resolved**: head behind base → GitHub update-branch requested, measured next pass; head current → body `Closes #N` rewritten to `Refs #N (closed by #M; this PR adds <files>)` with the `<!-- hive:supersession-resolved issue=N closer=M -->` marker, one notice, PR continues in its lane; nothing meaningful left → closed with `hive/superseded` |
| `author/hive` below the repo's L6 level in force | `needs-human` + `Parked` fact → `stage/085-needs-decision` | same |
| `author/human` / `author/clanker` | notice, Review Queue decision, optional grace-window close | closing claim: `needs-human` + `Parked` fact → `stage/085-needs-decision`, notice lists the files; reference only (`Refs #N`, `Part of #N`, branch name): notice lists the files, no park |

**Conflicting hive PR (`governor.auto_close_superseded`, default on).**
A hive-authored PR whose closing targets are all closed, one of them by a
different merged PR, and whose head GitHub reports as conflicting
(`mergeable_state: dirty`, or update-branch refused with HTTP 422 "merge
conflict") has nothing of its own left to rebase and measure: at the
repository's L6 level in force the hive closes it itself —
`hive/superseded`, one notice naming #M (edited in place when the sweep
already left one), stage engine told it is closed — without asking a person.
The same rule runs in three places so no review
cycle is spent on it: the self-authored auto-merge lane, before any verdict
or gate is read; the supersession sweep's self-resolution; and
close-on-merge of #M (`CloseSupersededHivePRsForMergedPR`), so the
superseded PR closes in the same breath as the merge. A hive PR whose files
are a subset of #M's closes the same way whether or not it conflicts. A
human-authored PR is never auto-closed by this rule (it keeps the notice
and the decision); a hold / exempt label, `hive/supersession-keep-open`, a
`needs-human` a person applied, or a repository whose level in force is
below L6 keeps the PR open. With
the knob off the previous behaviour stands: the refusal is reported once
and the PR waits for a person. hivecommons/hive#14965 (`Fixes #14952`,
closed by #14957's merge, conflicting) sat at `stage/085-needs-decision`
for over an hour this way until the owner clicked close-superseded.

The sweep never writes `needs-human` without the `Parked` fact, so the
chevron and the label agree in the same pass; and it never parks a hive PR
at the repository's L6 level in force for a decision the hive can make. A
contributor PR that only
*references* the closed issue never claimed to deliver it, so its closer did
not supersede the PR: it gets the notice, not the park (#13959 and #14090,
`Part of` / `Refs` a closed tracker, sat at 085 for this —
hivecommons/hive#14155). A `needs-human` a person applied is an
instruction: the sweep leaves that PR alone. The hive's own `needs-human`
clears with its cause: it is released when the hive takes a hive PR's
resolution over, and on any PR when the supersession the notice announced no
longer holds (claimed issue reopened, claim rewritten, link downgraded to a
reference) — the sweep's "Decision needed" notice plus a hive-applied label
is the sweep's park; the stage engine re-derives the lane stage on the
next auto-merge pass (leaving 085 is never a regression). The body marker is
the idempotence key: a resolved PR still references a closed issue, and
without the marker the next sweep would treat it as a fresh supersession.

### Modifiers, not stages

These existing labels qualify a stage and may coexist with any stage label;
the reconciler never touches them: `hold` / `hold/*`, `needs-human`,
`blocked`, `needs-rebase`, `hive:unauthorized` (the App lacks a permission
for the next step; see the reference table),
`hive/likely-done`, `hive/partially-addressed`, `hive/verified-open`, `hive/verify-close` (a 045 park, see below),
`hive/claimed-by-<who>` (the grey "who" modifier a stage cannot carry),
`lgtm`, `role/*`, `author/*`, `dco` / `no-dco`, and the agent provenance
labels.

`hive/partially-addressed` and `hive/verified-open` are *merged-PR evidence*,
not stages, and stay coherent with the stage model: both describe what a PR
that already merged did (or did not) finish, while the stage says where the
issue is *now*. An issue wearing them is back in the pipeline — `010` once
nothing covers it, `020`/`030`/`040` as new work starts — and the two labels
tell the next kick and the close-on-merge sweep how to treat it: do not
re-verify, do not label `hive/likely-done` from the same stale claim,
implement the remainder (`src/pkg/scheduler/kickmessage.go`,
`src/pkg/github/prclaims.go`, `src/pkg/github/task_list_sweep.go`,
`src/cmd/hive/verifyonce.go`). They are not a second stage and are not
retired.

A partially-addressed issue the scanner verified complete leaves that
loop: its verify-once note ends with
`<!-- hive:verification verdict=complete prs=N -->`, and the issue stage
sweep closes it as completed (evidence comment citing the merged PRs) or,
when a guard is not met, parks it at `stage/045-needs-decision` with
`hive/verify-close`, the verify-close lane the activity monitor shows with
a one-click **Close as completed** (`src/pkg/github/verified_close.go`).
The lane is a park label rather than a numbered stage: issue stages run
010 to 045 and PR stages 050 to 100, so a `stage/050-…` issue stage would
cross the kinds the stage table keeps disjoint.

#### `hive/claimed-by-<who>`: one rule for the suffix

`<who>` names the **kind of party** accountable for the claim, derived from
the claim marker by `claims.ClaimedByLabel` (`src/pkg/claims/claimedby.go`).
A GitHub login is **never** part of a label name (owner decision 2026-10-19,
reported from #13041 / #13042 where `hive/claimed-by-clubanderson` appeared):
a per-login label mints one label per person in every repo and leaks
identities into the label vocabulary. The claimant's login lives in the
claim record (ledger), the `<!-- hive:claim who=<login> … -->` marker
comment (an MCP-queue agent claim writes `who=<sponsor>/<name>` instead, never a login, so it does not satisfy the contributor-lane claim-marker path and relies on the registry path) and the dashboard claim detail (`@login` next to the claim).

| Claim | Marker | Label |
|---|---|---|
| A person — dashboard, `/claim`, hivectl, or a Copilot CLI / Claude Code / Codex session acting on their behalf | `kind=human who=<login>` | `hive/claimed-by-human` |
| A relay contributor or external bot | `kind=contributor` / `kind=external`, `who=<login>` | `hive/claimed-by-human` |
| An external agent claiming through the contributor MCP queue | `kind=contributor`, `who=<sponsor>/<name>` | `hive/claimed-by-human` |
| A hive agent with no human principal | `kind=agent who=<agent>` | `hive/claimed-by-<agent>` (e.g. `hive/claimed-by-scanner`) |

**A person outranks a contributor, ledger entry or not.** The ledger ranks
`kind=human` over `kind=contributor`, but an owner's claim made outside it
(the assignee set by an owner or maintainer, a `/claim` comment, or
`hive/claimed-by-human` applied by hand rather than by the hive) used to leave
a live contributor lease untouched (#18866: the owner claimed at 03:21Z and the
contributor still opened a PR at 03:32Z). Since
[#18899](https://github.com/hivecommons/hive/issues/18899) the contributor
claim's admission check reads those signals, so the next renewal or the
five-minute release tick releases the lease (reason `human claim: ...`), yanks
the relay task and records the person as the claim holder; see
[Maintainer commands](../maintainer-commands.md#claiming-an-issue). The hive's
own `hive/claimed-by-human` label (applied for a person's or a contributor's
ledger claim) is never read as a person's claim; only a hand-applied one is.
On a hive with `governor.claims.enabled` on, the label the hive wrote mirrors
the ledger: the stage sweep removes it from an issue the ledger holds no live
claim on and that carries no live `hive:claim` marker. A label a person with
write access applied by hand is that person's claim instead
([#25982](https://github.com/hivecommons/hive/issues/25982)): the sweep
records it in the ledger as `kind=human who=<labeler>`, dated by the label,
and leaves it on. It holds every agent lane, including an agent session that
runs under the labeler's own login, for one `governor.claims.human_ttl_s`
from when it was applied; after that it has lapsed and comes off like any
stale label. Before that it is released like any person's claim once
`governor.claims.no_evidence_release_s` (default 30m) passes with no sign of
the labeler's own work on the issue: the hive takes the label off itself,
removes the labeler's own assignment and posts one plain comment, asking
nobody ([Claimed is a short state](../simple-workflow.md#claimed-is-a-short-state)).
Taking it off by hand releases the claim (the holder, or a hive
owner as an override). This needs the hive to run as a GitHub App, so its own
label writes are told from a person's. Claims-off hives leave the label
alone.

A backend or model name (`copilot`, `claude`, `codex`, `gemini`, `pi`) is
**never** a suffix: it names the tool, not who answers for the work. A
hive-agent claim whose name is a backend falls back to
`hive/claimed-by-agent`; a human/contributor claim with no usable login gets
no label. An agent name is reduced to `[A-Za-z0-9_-]`; `human` and `agent`
are both reserved (no hive agent may be named either —
`config.ValidateAgentName` refuses both at every entry point, and the loader
drops one a hand-edited config still carries, so the agent is not silently
anonymous), and a `kind=agent` holder whose sanitized name collides with
either, whatever spelling it arrived in (`@human`, `hu man`, any case), maps
onto the `hive/claimed-by-agent` fallback, so no machine claim can wear the
generic human label; a name that collides with the fallback is refused by
`config.ValidateAgentName` rather than minted as an ordinary label
([#29008](https://github.com/hivecommons/hive/issues/29008)). The guard
lives in `claims.ReservedClaimSuffix`, the one collision rule both the label
derivation and the name validation ask, so it binds every hive running this
code — including another hive's agent on a shared repository, whose claims
map onto the fallback rather than minting `hive/claimed-by-human` there.
`session=` / `hive=` are not inputs. The
writers all go through the helper — the claim relay (`hive-open-issue claim`,
`src/pkg/github/issue_inprogress.go`) and the claim-ledger hooks
(`src/cmd/hive/claimswire.go`, `Client.ApplyClaimedByLabel`), which add the
claim's own label and strip only backend-named `hive/claimed-by-*` labels
and the claim holder's own retired per-login label when a claim lands
(another party's label is kept unless a new agent claim finds trusted App
comments proving the latest human-principal claim was explicitly released;
then its stale `hive/claimed-by-human` label is cleared), and remove the holder's labels — only the
holder's, generic plus legacy per-login — when the ledger releases or hands
the claim over. The ledger maintains at most one live claim per (repo,
issue); thus, co-party `hive/claimed-by-*` labels on the same issue arise
only from hand-applied labels or persistent debris left by an earlier holder,
never from the ledger modeling concurrent co-parties. The issue reconciler
heals the malformed forms a hand-applied or pre-upgrade label can introduce:
a backend-named suffix is swapped for the live holder's label (dropped when
the issue carries no live claim) and the live human holder's
`hive/claimed-by-<login>` is swapped for `hive/claimed-by-human`; any other
label is never touched.

**Retired per-login spelling.** `hive/claimed-by-<login>` is still *read* as
a human claim everywhere — every consumer (GFI exclusion, the dashboard
claimed band, the `issue:claimed` your-turn kind, the origin-marker signal
list) matches the `hive/claimed-by-` prefix, so nothing changes meaning
during the transition. Nothing writes it any more. On boot the one-shot
`MigrateClaimedByHumanLabels` sweep (`src/pkg/github/claimed_by_human_migration.go`,
marker `/data/claimed-by-human-label-v1.done`, report
`/data/claimed-by-human-label-v1.json`) lists the `hive/claimed-by-*`
definitions in each configured repo, skips the generic label, the `agent`
fallback, backend names and this hive's agent names, moves every open item
carrying a remaining (per-login) label to `hive/claimed-by-human`, records
the login it carried in the report and the write audit
(`claimed_by_label_migrated`), and deletes the per-login definition once no
open item carries it. An item whose live ledger claim is a hive-agent claim
named by the label (another hive's agent on a shared repo) is skipped and
that definition kept. A failed write leaves the marker unwritten so the
next boot retries.

### Migration from retired labels

`🐝 covered by PR` (and its pre-#11888 spelling `hive/covered-by-pr`), the bare
`claimed` label and `hive/in-progress` are **retired**: their meaning is
carried by `stage/040-covered-by-pr`, `stage/020-claimed` and
`stage/020-claimed` / `stage/030-pr-in-progress`. Claim *detection* never read
those labels — it uses the `<!-- hive:claim … -->` marker comment
(`claim_source=marker`), assignees and the ledger — so removing them changes
no gate. On the first cycle after upgrade the reconciler removes them from
every open item it writes a stage for, so open items lose
`claimed` / `hive/in-progress` / `🐝 covered by PR` and gain their stage label;
the repo-level labels can be deleted afterwards. The legacy writers are gone:
the claim relay and ledger mirror write `stage/020-claimed` /
`stage/030-pr-in-progress`, the issue stage reconciler writes `stage/040-covered-by-pr` (planning against the labels GitHub returned, not the in-memory covered annotation — [#13316](https://github.com/hivecommons/hive/issues/13316)),
and the in-progress sweep still recognises `hive/in-progress` as a trigger for
one migration cycle so a lapsed mark from an older spoke is cleared rather
than orphaned. `hive/claimed-by-<who>` is kept as the grey "who" modifier.

Prow's `dco-signoff: yes` / `dco-signoff: no` are **not** retired by the
hive (#13125): Prow and the DCO workflow own them and re-add them on every
sync, so the stage pass leaves them alone and only writes its own `dco` /
`no-dco`. Readers accept the Prow pair as a fallback verdict. Retiring them
is a Prow `plugins.yaml` (kubestellar/infra) change, not a hive write.
