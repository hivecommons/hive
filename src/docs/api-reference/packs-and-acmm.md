# Dashboard REST API reference — Packs and ACMM

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.

For a PR hold release, send `{"held": false, "type": "pr", "head": "<displayed head SHA>"}`. When hold labels are present, a missing or changed head returns `409` before any label is removed; refresh and review the current head before retrying. Issue releases do not require a head.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/packs` | Dashboard auth/session | Packs List | `pkg/dashboard/api.go` |
| `POST` | `/api/packs/{level}/apply` | Owner only | Pack Apply | `pkg/dashboard/api.go` |
| `GET` | `/api/packs/{level}/preflight` | Owner only | What the level's pack needs before applying it. Read-only. Returns `{level, name, requires, ready, unmet: [{id, reason, settings, anchor}], notes: [string]}`: `requires` is the pack's declared `requires:` list, `unmet` reports unconfigured requirements (`ioscan-classifier`: a model endpoint or a tool-less `ioscan.classifier.backend` when the level makes the classifier fail closed; `trajectory-reviewer`: a reviewer endpoint and model while Trajectory Review is on; `github-app-permissions`: GitHub repository installation grants). `notes` describes agent token-tier limits without affecting `ready`; it may be null when empty. Forgejo repositories are skipped. A failed permission lookup is reported separately from a missing grant. `settings` names where to fix a requirement; `anchor`, when present, opens its Settings field. | `pkg/dashboard/api.go` |
| `PUT` | `/api/packs/level` | Owner only | Set the ACMM level. Body `{"level": N}` persists and applies the pack; optional `{"release_level_holds": true}` performs a deliberate one-off release of Hive App level-applied `hold` labels for the transition. Level holds are otherwise never auto-released. When the change makes the L6 self-authored merge sweep eligible, the success body adds `self_merge_sweep_active`, `level_changed_at`, `level_holds_pending: [{repo, number, title, url, agent}]`, and `repos: [{repo, auto_merge}]` so the dashboard can show the owner an informational notice and repo toggles. | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/rescan` | Dashboard auth/session | Start a re-enumeration of watched repositories' open issues/PRs for the dashboard Projects cards. Answers `202` immediately (the counts are the previous scan's) and runs the scan in the background; read the outcome from `GET`. `200` only when debounced. The scan is read-only with respect to agents/governor actions, collapses concurrent requests, and debounces repeated presses for 30 seconds (`repoRescanDebounce`) so the button cannot hammer GitHub | `pkg/dashboard/api.go`, `pkg/dashboard/api_repos_rescan.go` |
| `GET` | `/api/repos/rescan` | Dashboard auth/session | Report the latest rescan without starting one: `in-progress` while the background scan runs, `rescanned`/`failed` once it settles, `idle` before the first request. The dashboard polls it after `POST` answers 202 | `pkg/dashboard/api.go`, `pkg/dashboard/api_repos_rescan.go` |
| `POST` | `/api/repos/pause` | Owner | Quiet ONE repository without stopping the hive: agents stop writing to it and stop being handed work on it, while it keeps its dashboard card and ACMM eval. Body `{"repo": "...", "reason": "..."}` — the repo travels in the body because a `project.repos` entry may be an explicit cross-org `owner/name`. Records who/when/why; `changed: false` marks a no-op re-pause and leaves the original provenance intact; `persisted: false` means the pause is in force but could not be written to config. Rejects a repo outside `project.repos`. See [per-repo agent pause](../repo-pause.md) | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |
| `POST` | `/api/repos/resume` | Owner | Lift a repository's pause. Unlike pause, does not require the repo to be in `project.repos`, so a pause left behind by a removed repo can still be cleared. A repo GitHub reports as archived stays paused whatever this lifts: the answer is `status: "paused"` with a `warning` — `<repo> stays paused: repository is archived on GitHub; it resumes by itself when unarchived` — instead of a resume it cannot deliver, while `changed` says only whether the operator's own entry was lifted; the pause is observed state that comes off by itself once the repo is unarchived. See [per-repo agent pause](../repo-pause.md#archived-repositories) | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/repos/pauses` | Dashboard auth/session | Every repo pause with its provenance. Read-only — the same state is already on the repository cards | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |
| `POST` | `/api/repos/open-prs` | Repo write or owner to narrow; owner to widen | Set one repository's open-PRs mode (`project.repo_policies[].open_prs`). Body `{"repo": "...", "mode": "on" \| "off" \| "workflow_only"}`. Works at every ACMM level. Narrowing (toward `off`) needs repo write or owner, widening needs a verified owner, as for auto-merge. Returns `mode`, `effective` (after `project.open_prs`), `changed` and `persisted`. Rejects a repo outside `project.repos`. See [Settings: Repos](../settings.md#open-prs-per-repo) | `pkg/dashboard/api_repo_open_prs.go`, `pkg/dashboard/api.go` |


| `GET` | `/api/repos/{owner}/{repo}/hold-permission` | Dashboard auth/session | Reports whether the signed-in user can toggle hold chips for a repository card. Owners are allowed; otherwise the server checks GitHub `repos/{owner}/{repo}/collaborators/{user}/permission` and briefly caches the effective permission | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_hold.go` |
| `GET` | `/api/repos/{owner}/{repo}/items/{number}` | Dashboard session | Per-item detail for the activity monitor's decision badge: `{repo, number, stage, stage_slug, operator_actions[], operator_action_count, last_operator_action}`. See [details](#get-apireposownerrepoitemsnumber). | `pkg/dashboard/api.go`, `pkg/dashboard/operator_actions.go` |
| `GET` | `/api/repos/{owner}/{repo}/items/{number}/provenance` | Dashboard session | Where an item came from, for the activity monitor's provenance icon: `{opened, clankers[], attempts[]}`. `opened` is `{by, kind, agent, model, at}` from the board's row; `clankers[]` is everyone the hive recorded working on it, newest first (`login`, `contributorId`, `initials`, `role`, `action` = `reviewed`/`fixed`/`claimed`, `head`, `at`, `count`); `attempts[]` are the worker turns on a pull request that needed a push, newest first (`login`, `model`, `at`, `outcome`), from the same fix-attempt history the row lists (hivecommons/hive#28269). Fields that are not known are absent. The *Let hive decide* plan carries the same fields from the same function. No GitHub request. | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/hold` | Owner or repo write/maintain/admin | Add or remove a dashboard hold chip for an issue or PR. Body `{"held": true}` adds the hive's exact-match canonical `hive-pause/<hive-id>` label (shortened with a hash suffix when the plain spelling would exceed GitHub's 50-character label cap, [#17037](https://github.com/hivecommons/hive/issues/17037)); `{"held": false}` removes exactly the labels causing the hold (`hive-pause/<hive-id>` and/or generic hold labels) and never removes `hive/<hive-id>` provenance. A GitHub failure answers `424` with the step and GitHub's reason — never `502`/`503`, which the hosted Ingress replaces with its generic "hive unavailable" page. Every toggle writes an audit-log entry; the #8851 upgrade migration writes `/data/hive-hold-migration-<hive-id>.json` with audit-backed, provenance-only, and ambiguous legacy `hive/<hive-id>` classifications. | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_hold.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/decision` | Owner or repo write/maintain/admin, signed-in GitHub user | Record an operator decision from the activity monitor's row menu / selection bar. See [details](#post-apireposownerrepoitemsnumberdecision). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_decision.go` |
| `GET` | `/api/notes` | Signed-in GitHub user (or verified owner) | Maintainer notes — the private per-item notes maintainers leave each other on Activity Monitor rows ([#maintainer-notes](../operator-reference.md#maintainer-notes)). `?repo=owner/name&number=N` lists one item's live notes oldest first; with no query, every live note in the hive (the SPA's count badges). `{notes: [{id, repo, number, author, text, created_at}]}`. Never read from or written to GitHub. | `pkg/dashboard/api.go`, `pkg/dashboard/api_maintainer_notes.go` |
| `POST` | `/api/notes` | Owner or repo write/maintain/admin, signed-in GitHub user | Append a maintainer note. Body `{repo, number, text}` — `text` is plain text up to 2000 characters; the author is the dashboard session's GitHub login, never a body field. `401` signed out, `403` without write on the repo, `400` for an empty/oversized note or a bad item. `201 {ok, note}`; appended to `/data/maintainer-notes.jsonl`, audited as `maintainer_note_add`, and broadcast as the `maintainer-notes` SSE event `{seq, repo, number, count, action}` so other maintainers' browsers refresh the row. | `pkg/dashboard/api.go`, `pkg/dashboard/api_maintainer_notes.go` |
| `DELETE` | `/api/notes/{id}` | The note's author, or a verified owner | Tombstone a maintainer note (append-only store: a `deleted_at` record, never a rewrite). `404` unknown or already deleted, `403` for anyone else. `{ok, note}`; audited as `maintainer_note_delete`, broadcast as `maintainer-notes`. | `pkg/dashboard/api.go`, `pkg/dashboard/api_maintainer_notes.go` |
| `POST` / `GET` | `/api/repos/{owner}/{repo}/items/{number}/decide-delegated` | Same as `…/hold` (owner or repo write), signed-in GitHub user; `decisions.delegate.enabled` (403 when off) | *Let hive decide* See [details](#post--get-apireposownerrepoitemsnumberdecide-delegated). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_decide_delegated.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/decide-delegated/plan` | Same as `…/decide-delegated` | Preview for *Let hive decide* See [details](#post-apireposownerrepoitemsnumberdecide-delegatedplan). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_decide_delegated_plan.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/blocker/recheck` | Same as `…/hold` (owner or repo write), signed-in GitHub user | *Re-check permissions* on an issue parked on a capability blocker (#15099): probes the GitHub App installation's permissions; when the missing permission is granted, clears every ledger entry blocked on it and un-parks the item (`{result: {outcome: "released", …}}`), otherwise `{result: {outcome: "no-effect", reason: "blocker", options: [...]}}`; 404 when the item has no blocker, 409 when the blocker is not a capability gap | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/blocker/close-partial` | Same as `…/hold` (owner or repo write), signed-in GitHub user | Option (c) on a capability blocker (#15099): labels the issue `hive/partially-addressed`, posts the operator's `{"comment"}` naming what remains and closes it; the ledger entry is cleared | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/accept-triage` | Owner or repo write/maintain/admin | Accept triage on an issue from the activity monitor's row menu — what a maintainer accepting triage on GitHub does by hand See [details](#post-apireposownerrepoitemsnumberaccept-triage). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_accept_triage.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/sha-waiver` | Owner or repo write/maintain/admin | Waive or restore the SHA-hold requirement on an issue from the activity monitor's row menu. Body `{"waived": true\|false}`. Waiving adds the persistent `sha-waived` label (created if missing), removes `needs-sha` at once and posts one App-authored comment with a `<!-- hive:sha-waived by=<login> -->` marker; restoring removes `sha-waived`. A repeat is a no-op; pull requests are 404. Returns `{ok, repo, number, waived, added, removed, minStatusSeq, result}`. Audited as `repo_item_sha_waiver`. | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/sentinel-confirm` | Owner or repo write/maintain/admin | **Confirm safe** on the activity monitor's human-gate pill ([#17470](https://github.com/hivecommons/hive/issues/17470)) See [details](#post-apireposownerrepoitemsnumbersentinel-confirm). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_sentinel_confirm.go` |
| `GET` | `/api/acmm/evaluation` | Dashboard auth/session | ACMMEvaluation — combined codebase + operational result, cached server-side for 1 hour (`acmmEvalTTL`). See [details](#get-apiacmmevaluation). | `pkg/dashboard/api.go`, `pkg/dashboard/api_acmm_eval.go` |
| `POST` | `/api/acmm/issue` | Owner only | ACMMCreate Issue — files on GitHub or, with `governor.acmm.issue_tracker: work_source` / body `tracker: "work_source"` on a Linear-sourced hive, on Linear; response `tracker` says which. A GitHub response lists the `labels` the issue carries; when a label could not be created or found (for example `acmm` without permission to create labels), only that label is left off and named in `labels_missing`, so a gap issue filed without `ai-fix-requested`, which may never reach the work queue, is never reported as a plain create ([#25113](https://github.com/hivecommons/hive/issues/25113)). See [ACMM policy matrix](../acmm-policy-matrix.md#where-acmm-gap-issues-are-filed) | `pkg/dashboard/api.go` |
| `GET` | `/api/acmm/issues` | Owner only | Preview a batch of ACMM gap issues for one managed repository without writing anything. See [details](#get-apiacmmissues). | `pkg/dashboard/api.go`, `pkg/dashboard/acmm_issue_batch.go` |
| `POST` | `/api/acmm/issues` | Owner only | Confirm a preview from `GET /api/acmm/issues` and file it. See [details](#post-apiacmmissues). | `pkg/dashboard/api.go`, `pkg/dashboard/acmm_issue_batch.go` |
| `GET` | `/api/acmm-recommendation` | Dashboard auth/session | Advisory level-up recommendation (`acmmadvisor.Recommendation`, JSON): never changes the applied level — see [ACMM advisor](../acmm-advisor.md) | `pkg/dashboard/api.go` |
| `GET` | `/api/hive-advice` | Dashboard auth/session | Weekly owner advice (`hiveadvisor.Result`, JSON) shared with the advisory digest: recommendations with `items`, `links` (Overview export paths) and `bands`; `bands[]` rule text; `counts` naming the governor actionable queue vs. the Overview total. Which recommendations show is frozen for 7 days; their numbers refresh every call — see [Owner advice](../advisory.md#owner-advice) | `pkg/dashboard/api.go`, `pkg/dashboard/api_hive_advice.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/repos/{owner}/{repo}/items/{number}

Per-item detail for the activity monitor's decision badge: `{repo, number, stage, stage_slug, operator_actions[], operator_action_count, last_operator_action}`.
`operator_actions[]` is the server-side ledger of every row action submitted from the dashboard (hold/release, decision, decide-delegated, send-to-human, accept-triage — recorded by `recordOperatorAction` around those routes) as `{action, actor, at, note, target, outcome: pending|applied|no-op|failed, detail, head_sha, stage}`;
`last_operator_action` adds the derived `state` (`waiting|addressed|stuck|pending|failed|executing`), `stuck_after_seconds` and `followed[]` (the stage hops after the action).
For an applied `release-queue` the state is read from the fix queue and the release's own record instead of the clock (hivecommons/hive#26254): `waiting` while it is queued,
`executing` while a relay works it, `stuck` at once when the relay's run ended without a commit, without a report, or with a push GitHub could not confirm,
`addressed` when a commit landed or the queue dropped the item because its reason cleared;
`progress` says which in words, `progress_at` is when that happened and `human` is what to press.
The same `last_operator_action` / `operator_action_count` ride every stage-tracker row and linked PR.
Persisted in `/data/operator-actions.json`; `HIVE_OPERATOR_ACTION_STUCK_AFTER` (default `30m`) sets the stuck window.
Rows also carry `rebase_merge: {state: approved|rebasing|ci-pending|merged|failed, actor, base, text, fail_reason, conflict_files[], armed_at}` while a *Rebase, then merge as maintainer* follow-through is live or just settled (persisted in `/data/rebase-merge-followups.json`;
`fail_reason: foreign-head` when the head moved after the approval by someone other than the hive, so nothing merged), and `rebase: {attempt, max, exhausted, head, text}` on a conflicting PR the fixer is rebasing under the two-attempt loop guard (`/data/rebase-attempts.json`).


### POST /api/repos/{owner}/{repo}/items/{number}/decision

Record an operator decision from the activity monitor's row menu / selection bar.
The body is read strictly: a field the endpoint does not know (`dry_run`, say; there is no rehearsal mode) is `400` naming the field, with nothing done.
Body `{"decision": "approve"|"direction"|"model-reply"|"close-superseded"|"close-wontfix"|"close-read"|"close-issue"|"release-filed-for-help"|"give-back-to-agents"|"owner-will-do"|"adopt"|"reroute"|"release-queue"|"re-author"|"merge-now"|"queue-merge", "comment": "…", "type": "issue"|"pr", "head": "<displayed head SHA>", "bulk": "<one press of the Flow panel's Approve button>", "superseded_by": "#458", "force": true, "to": "<login>"|"any", "issue": 788}` (`force` only with `adopt`,
`to` only with `reroute`, `issue` only with `release-filed-for-help` on a PR;
an unknown `decision` is a 400).
`release-filed-for-help` ([#24141](https://github.com/hivecommons/hive/issues/24141)) posts one note naming the operator and the filer, then drops the `<!-- hive:filed-for-help <agent> -->` marker from the issue — on a PR row, from the same-repository issue its 085 park names, sent as `issue` — and answers `status: "released"`;
an issue with no marker, or a closed one, is a 409, and a paused repository answers a refused result.
`give-back-to-agents` ([#26501](https://github.com/hivecommons/hive/issues/26501), `type: "issue"` only; a PR is a 400) is the churn row's *Give it back to agents*: it posts one attributed note naming the operator,
then applies the `hive: churn-triaged` label the admission ladder itself reads (created with its colour and description when the repository does not carry it),
drops the tracker cache so the row stops reading as withheld at once, and answers `status: "given-back"` with `label` — the hive offers the issue to agents again on its next pass.
On an issue the board does not withhold for churn the same decision is *Hand it to an agent with access* ([#27810](https://github.com/hivecommons/hive/issues/27810),
the owner-step dialog's alternative): the step the hive left to the owner is handed to a worker instead — through the operator hand-over a maintainer's direction records,
so the park that holds the issue (`blocked`, `needs-human`, the needs-decision stage `stage/045-needs-decision` and its legacy spellings) comes off, `approved-direction` is applied and one reply records who handed it over and the direction (no at-mentions),
while a person's `hold` label is never touched and no churn label is added;
the answer is `status: "given-back"` with `label: approved-direction`; an issue not parked at all only gets the direction recorded, an issue on `hold` answers a refused result naming the label, and a closed one is a 409.
A paused repository answers a refused result on either branch.
`owner-will-do` ([#27810](https://github.com/hivecommons/hive/issues/27810), issue or PR) is *I will do it* on a step only a person can take: it posts one comment saying who takes the step and records the choice in the operator-action ledger,
and while that press is the newest decision on the item the row asks nothing and waits for that person ("Waiting for you: you said you will do this") — another decision,
a new PR head or a new stage ends the wait;
answers `status: "recorded"`, and a paused repository answers a refused result.
`model-reply` (`"reply": "<verb>"`) records one of the human-gate replies the repository's bound workflow model declares for the item's current state as a `/hive <verb>` comment attributed to the operator, on a parked issue or a pull request at one of the model's states (409 when the repository is not bound to a model, the verb is unknown, an issue is not parked or the pull request is closed;
on a PR the mapped label is applied, no park label comes off and the answer is `status: "model-reply-recorded"`; see [workflow-models.md](../design/workflow-models.md)).
On an issue parked at 045, `approve`/`direction` act exactly as a maintainer's `/hive approve` / `/hive decision <text>` comment would (labels, `approved-direction`, stage-engine Unparked fact, reply comment naming the operator).
A `direction` on an open issue that is **not** parked is recorded as well (`status: "direction-recorded"`): `approved-direction` is applied and one reply records the text, no parking label comes off, and the issue is offered to an agent with that direction until a pull request opened after it covers the issue ([#25980](https://github.com/hivecommons/hive/issues/25980));
a direction the hive will not act on (the issue is closed, or carries a hold label) answers 200 with `status: "refused"` and the reason in `result.outcome`;
an `approve` on an issue that is not parked is recorded the same way as a direction ("go with the recommendation", `status: "direction-recorded"`) whenever the board's row for the issue carries the needs-decision marker,
and still answers 409 on an issue no row asks about — unless the row's pending question is whether to close an issue the hive verified as done (the issue still carries `hive/verify-close`,
`hive/already-done`, `hive/covered-by-pr` or `hive/likely-done`, read live from GitHub, so a stale row whose label is already gone keeps the ordinary path): there `approve` is the yes to that question and closes the issue as completed,
exactly as `close-issue` does.
On a PR parked at 085 (`type: "pr"`), `approve` posts the `/lgtm` and `/approve` commands as two comments attributed to the operator, records the approval against the head as the human answer to a `requires_human` / decision-requested verdict (the lanes and the stage engine honour it like a trusted merger's Approve review),
lifts `needs-human`, clears the sentinel label and acknowledges the bundle's sentinel findings for that head, re-derives the stage and drops the tracker cache — the response adds `released` (`approval-recorded`,
`needs-human`, `sentinel-label`, `sentinel-acknowledged`) and `stage`;
the merge gate decides from there (no review as the operator, no merge) — and `direction` records the text as a human change request against the head — the `/hive decision` fix lane — on a hive-authored PR,
and on a contributor's clanker PR (`author/clanker` / hive attribution markers) where the text is posted to the contributor's hive and the PR moves to `stage/072-returned-to-contributor` (`status: "direction-returned-to-contributor"`),
unless the hive adopted that PR in place and can still push its branch: then the hive's own fixer takes the text, the PR stays at `stage/074-adopted-by-hive` and the answer is `status: "direction-recorded"`;
a person's PR, which no hive can carry direction to, answers 409.
`approve` given with `head` pins the approval to that revision: a pull request whose head is no longer the one the row showed is refused `409` (*Not approved: there are new commits since this was judged. Look at it again.*), writing nothing.
`bulk` ([#28692](https://github.com/hivecommons/hive/issues/28692)) names one press of the Flow panel's [Approve button](../flow-panel.md#your-turn), which covers several items at once: it takes pull requests only, each with its `head`, and overrides nothing — `400` otherwise (the name is at most 40 letters, digits and hyphens, and `override_reason` cannot ride along).
Because the page selects the rows, the server asks the board again: every item must still be one the adjudicator recommends approving, at the revision it judged — a row no longer on the board, a head that moved, or a recommendation that no longer stands answers `409`, writing nothing — and the approval's audit entry adds `bulk` (the press) and `adjudicator` (the adjudicator's reason).
The close variants first post a required comment naming the operator (and the superseding PR when `superseded_by` is given); a failed comment prevents closure.
`close-superseded` and `close-wontfix` close as **not planned**; `close-read` acknowledges an advisory issue and closes it **as completed**.
`close-issue` (`type: "issue"` only) closes the single named open issue **as completed**, at any stage, leaving linked PRs and other issues untouched; it returns 400 for a PR (including one sent as an issue), 404 when the issue is not found, and 409 when already closed.
It retains the existing permission and mutation gates, including the paused-repo `status: "refused"` result without writes.
`adopt` and `re-author` require `type: "pr"` and queue adoption via the `adoption/supersede` label (409 unless `governor.labels.stage.adoption` is enabled).
`adopt` with `"force": true` is *Adopt now* ([#15038](https://github.com/hivecommons/hive/issues/15038)): it bypasses the author's presence, the grace window and `maintainer_policy`, marks the stage record and nudges the automerge sweep so the adoption engine supersedes the head at once (responds `status: "already-adopted"` when nothing is left to do; 400 on the hive's own PR).
`reroute` (`type: "pr"`, `"to": "<clanker login>"|"any"`) hands the PR's follow-up work to another online clanker through the contributor fix queue, posts a `<!-- hive:rerouted … -->` note and arms a pickup timer that falls back to Adopt now after `governor.reroute.pickup_timeout`; answers `status: "rerouted"`, 409 when no clanker is online or adoption is disabled.
`release-queue` (`type: "pr"` only, [#25040](https://github.com/hivecommons/hive/issues/25040)) is the takeover-free alternative to both: it clears the `adoption/supersede` request label,
a queued *Adopt now*'s forced mark and a pending reroute, then enqueues the PR on the global contributor fix queue as a holder-less item any fix-capable relay,
hive lane or person may pick up (the author keeps the PR and their commits;
an attributed `hive:released-to-queue` note tells them); answers `status: "released-to-queue"`, 409 while a fix dispatch for the PR is already in flight on a lane (and `status: "already-adopted"` as a no-op on an adopted head), 400 on the hive's own PR or an issue.
On a PR at 090, `queue-merge` (*Approve and let hive merge*, the lead action) records an approval attributed to the operator and applies the automerge label — on a Prow repository, Tide's `approved` label beside `lgtm`, which the merge queue needs before it can merge — returning `status: "queued-for-merge"`;
on a pull request that is in line for a merge train (it already wears `lands-with-merge-train`, on a base the hive lands with [merge trains](../hive-merge.md#the-train-pull-request-one-pull-request-lands-a-train)) it writes the automerge label and not `approved`, and returns `status: "approved-lands-with-merge-train"`;
every other pull request is approved as before ([#27720](https://github.com/hivecommons/hive/issues/27720)) (on the hive's own PR, which the App cannot review, the queue note is a comment and the operator's approval is recorded as `approve` records it — `released` lists `approval-recorded`, `admitted`);
it answers `409`, writing nothing, when a gating check on the head is already red — the DCO sign-off (`DCO`/`dco`, summarized apart from the CI counts) included — naming the check ([#25635](https://github.com/hivecommons/hive/issues/25635));
hive's merge sweep merges on its next tick once CI is green and the head has soaked, and that recorded operator approval is the one thing that lets the sweep merge an untrusted-author PR (the merge comment names the operator).
`merge-now` (*Merge PR…*, secondary) re-reads the pull request at click time and refuses with `409`, writing nothing, unless the head is still the one the row showed (send that SHA as the optional body `head`;
without it the check only covers a head that moved between the two reads), its checks were read, at least one gating CI check reported, and every check on the head - the DCO sign-off (`DCO`/`dco`, summarized apart from the CI counts) included - is finished and green;
a head with no check runs and no statuses is not green, so a push that starts no workflow refuses.
Only then does it post an attributed comment and merge immediately through the hive's GitHub App, returning `status: "merged"`.
The `409`s are: the head is not the one shown, or moved between reads; the checks could not be read; no CI checks reported; a check (DCO included) failed, naming it; or `n` check(s) still running.
Both require `type: "pr"` and a verified owner or `merger` role in addition to the route's repo permission check; both refuse closed/merged PRs and the operator's own PR.
`merge-now` on a PR whose `mergeable_state` is `dirty`/`behind` instead answers `202` with `status: "rebase-queued"` (approval recorded, rebase kicked, merge follows via the follow-through once the hive's own rebase is green; a head pushed by anyone else fails the follow-through closed; `head-not-pushable` refusal on a fork without maintainer edits).
The head-identity `409` above applies on this path too — the approval is recorded against the head just read, so a row drawn before a new commit is refused instead of approving and rebasing content you never saw — while the CI `409`s do not: the rebase produces a new head and the follow-through waits for green on it.
`approve` on such a PR adds `rebase: {attempt, max, exhausted, head, text}` for the rebase episode it opened.
`approve`, `merge-now` and `queue-merge` on a PR with an open change request from a reviewer with write access ([#20067](https://github.com/hivecommons/hive/issues/20067)) answer 409 with `status: "changes-requested"`, `needs_override_reason: true` and `change_requests: [{reviewer, review_id, commit_id, url}]`, and write nothing;
resent with `"override_reason": "…"` and `"override_review_ids": [...]` naming every change request still open they proceed, the override covering exactly those change requests (`repo_item_decision_changes_requested_override` with the reason;
the refusal is `repo_item_decision_changes_requested_blocked`).
Every decision writes an audit-log entry (`repo_item_decision_*`, e.g. `repo_item_decision_adopt_now`, `repo_item_decision_reroute`).


### POST / GET /api/repos/{owner}/{repo}/items/{number}/decide-delegated

*Let hive decide*: enqueue a delegated-decision job in which the hive decides the parked item itself as the owner's delegate under `pkg/delegatedecision.PolicyText` and records it as a human decision (`/hive decision` comment with the `<!-- hive:delegated-decision … -->` marker, park labels off, `triage/accepted`, queue approval on a PR head).
On an early-stage issue nobody is moving (Open, Actionable or Claimed, and its next step is not being taken), the same job answers that instead (`pkg/dashboard/api_repo_item_decide_next_step.go`): the hive moves the issue — lifts `blocked` once everything the issue names is done,
releases a worker's stale claim, closes work it had already verified done, accepts a proposal that says what done means — or posts one sentence saying what the owner must do (`owner-must-choose-*` rule,
one comment, nothing else changed);
an issue that asks to grant, change or expose a credential or a security control is never moved; one that only mentions them is.
Body `{"type": "issue"|"pr", "reason", "caption", "sentinel_reason", "chosen"}` — a non-empty `chosen` (the preview dialog's button label) records the person's confirmation of the previewed decision,
so a close a person's own pull request otherwise only gets as a recommendation (its issue already fixed by a merged pull request) is carried out when the dialog had previewed that close (`… · previewed close-superseded`).
It covers that one item: a decision on an issue that fans out to its pull requests (`prs`) does not pass it on.
`POST` answers 202 with the job (`{id, status: "running"|"done"|"failed", decision: {verdict, rule, text, rationale, actions, keeps_park, ladder?: {decision, reason, ruled_out[]}}, notes, error}`;
`ladder` is set on contributor-PR decisions and names the rung that decided — `already-fixed` → `mergeable-as-is` → `rebase-then-merge` → `return-to-contributor` → `contributor-offline` — and why each rung above it did not apply);
`done` means the job ended, not that something was written: a pull request whose CI or review is unfinished ends `done` with `result.action: "no-effect"` and rule `mid-flight`.
A job that fails after the 202, or whose approval was recorded in the hive but not fully written to GitHub, also leaves one comment on the item with the reason (`<!-- hive:delegate-not-landed … -->`); 409 with the running job while one is in flight; `GET` reads it.
Rails: never merges, refuses items wearing `hold`, never grants secrets/permissions (`needs-owner` + `hold` instead), recommends only on hive policy/governance questions (keeps 085), and never decides a PR whose CI is running or whose review is incomplete on the current head — it answers `no-effect` (rule `mid-flight`, nothing written;
fails closed, "review state not yet loaded", when the PR's review state cannot be read from the tracker; per PR in the `prs` fan-out, where the PR is skipped and counted as such), and the policy itself never releases (`default-release`, `small-low-risk`) a head whose checks are pending (rule `ci-pending`).
Audited as `repo_item_decision_delegated[_failed]`; a `security-read-only-scopes` release adds `repo_item_decision_delegated_read_only_scopes` with the exact permission lines.
See [dashboard-sections.md](../dashboard-sections.md#let-hive-decide).


### POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated/plan

Preview for *Let hive decide*: runs the same owner-delegate policy with **no side effects** (nothing written, no job) and answers `{would, rule, acting, title, summary, why, consequences[], ladder, mergeable_as_is, alternatives[], writes: false, prior, notes, cannot, owner_action}` — `summary` is one verb-first sentence with no "Hive would:" prefix (*Send #15332 back to its author with one instruction: make CI green,
nothing else.*), `why` one short line (*CI is red.*), `consequences` at most two items, `ladder` the rung that decided with its `ruled_out` list, and `mergeable_as_is` whether an as-is merge is honest (the queue-merge and merge-now alternatives are dropped when it is not);
`cannot` with `owner_action` (a row-action option, `{action, label, enabled, url?}`) marks a decision the hive leaves to you — `summary` is then your step and the plan carries no consequences.
The dialog shows **Cancel** / **Let hive do that** — or, on a single-item plan with `owner_action`, the owner step's own button in its place — plus **Approve and let hive merge** (or **Merge PR…** when the hive would approve anyway) only when `mergeable_as_is`; only then does the SPA post `…/decide-delegated` with `chosen` naming the button, and a click on the owner step's button takes that step.
While CI or review is still running on the PR's head it answers what the decision would: `would: refused`, `rule: mid-flight`, `cannot: true` and no alternatives.
A transient GitHub failure (5xx, timeout) is retried twice with backoff before the plan gives up.
When GitHub refuses the read for its rate limit, keeps failing, or has not answered inside `decisions.delegate.preview_budget`, an item on the board is previewed from the board instead: **200** with `source: "board"`, `unchecked` naming the reason (with the reset time) and what was not read, and no merge alternative.
A request with `X-Hive-Prefetch: 1` and an item the board does not list get the failure.
A failure answers `{ok: false, error, reason, retryable, attempts, elapsed_ms, hive, hint}` under **409** when the item is no longer open (`reason: not-open`) or **424** when a read it depends on failed (`github`), is not configured (`config`), the plan itself failed (`plan`) or the forge has not answered inside `decisions.delegate.preview_budget` (default 3s;
`slow`, with `Retry-After: 1`: the hive keeps reading, asking again joins that read, and the dashboard does so by itself up to four times while the dialog says GitHub is answering slowly) — never 502/503, which the hosted Ingress intercepts and replaces with its generic *hive unavailable* page (hivecommons/hive#16776).
See [dashboard-sections.md](../dashboard-sections.md#let-hive-decide).


### POST /api/repos/{owner}/{repo}/items/{number}/accept-triage

Accept triage on an issue from the activity monitor's row menu — what a maintainer accepting triage on GitHub does by hand: adds the reporter-trust triage label (`triage/accepted`, or the first of `issue_filter.reporter_trust.untrusted_require_labels`;
the label is created in the repo if missing) and removes the awaiting label (`needs-triage` / `reporter_trust.awaiting_label`) and a Hive-written `stage/015-triage-needed`.
Empty body.
Returns `{ok, repo, number, acceptLabel, added, removed, alreadyAccepted, minStatusSeq}`; an issue already carrying the accept label with nothing left to remove is a no-op (`alreadyAccepted: true`, no write, no audit). 404 for a pull request or an unknown item.
The status snapshot's labels are patched so the next reconcile reads 010 Actionable before the engine's own 015 → 010 derivation.
Every write is audited as `repo_item_accept_triage` under the dashboard user.


### POST /api/repos/{owner}/{repo}/items/{number}/sentinel-confirm

**Confirm safe** on the activity monitor's human-gate pill ([#17470](https://github.com/hivecommons/hive/issues/17470)): a person confirms a sentinel finding is intended.
Body `{comment?, type?}` (`type` is `pr` or `issue`, comment ≤ 4000 characters).
Posts the confirmation as a comment first — `<!-- hive:sentinel-confirmed -->`, `@user confirmed the sentinel finding safe from the dashboard.`, then the comment text — and removes every label matching the configured sentinel label (`sentinel.label`, default `sentinel-alert`, case-insensitive).
Returns `{ok, repo, number, label, removed, alreadyClear, result}`; with no sentinel label on the item the comment is still posted and `alreadyClear` is true. 403 for a repository the hive does not watch.
Audited as `repo_item_sentinel_confirm` under the dashboard user; the operator-action ledger records it as `confirm-sentinel`.


### GET /api/acmm/evaluation

ACMMEvaluation — combined codebase + operational result, cached server-side for 1 hour (`acmmEvalTTL`).
`?refresh=1` (the dashboard's "🔄 Re-evaluate" button, #5877) bypasses the hourly TTL but is debounced server-side: requests within 1 minute of the last evaluation (`acmmRefreshDebounce`) still serve the cache, since a full refresh costs up to ~29 GitHub GetContents calls per repo.
The response's `last_evaluated_at` timestamp reports when the cached evaluation was computed.
When the cache has expired (or `?refresh=1` asks) while the GitHub API budget is conserve or critical, the pass is skipped with no GitHub calls: the last result is served with `stale: true` and `stale_reason`, or, before any pass has run, an empty result with `error` set to the same reason.
`?view=criteria` answers a slim per-criterion projection instead of the full evaluation: `{last_evaluated_at, repo_results: [{repo, criteria_results: [{id, name, level, passed, recommend, recommend_reason}]}], issue_tracker, stale, stale_reason, error}`, with each `repo` as an `owner/name` slug;
add `&repo=<name or owner/name>` to keep one repository (`404` when it is not in an error-free evaluation).
It is the read the batch gap-issue preview below selects from


### GET /api/acmm/issues

Preview a batch of ACMM gap issues for one managed repository without writing anything.
Query `selection=<JSON>`: `{repo, criterion_ids: [...]}` or `{repo, all_recommended: true}` (exactly one of the two), plus optional `levels: [0-6]`.
`repo` must be in `project.repos` under `project.org` (`400` otherwise; `400` for a malformed or invalid selection).
Answers `{repo, tracker, team, preview_id, items: [{criterion_id, level, title, action, reason, issue_number, issue_url, identifier}]}`, where `action` is `create`, `reuse` (a matching open issue already exists) or `skip` with a `reason` (outside the selected levels, already passes, not recommended, unknown criterion, or the duplicate check failed).
The actionable rows are saved under `preview_id`, bound to the signed-in owner, for 10 minutes (`adminmcp.DefaultConfirmationTTL`); `Cache-Control: no-store`.
`503` while the ACMM evaluation is erroring or stale, `404` when the repository is not in it


### POST /api/acmm/issues

Confirm a preview from `GET /api/acmm/issues` and file it.
Body is exactly `{"preview_id": "…"}` (unknown fields or a second value are `400`).
The preview is consumed once and only by the owner who made it: an expired, already-used or other owner's `preview_id` is `409` (preview again), as is a change of the repository's issue tracker or team since the preview; a repository no longer managed is `400`.
Files only the rows the preview marked actionable, on the same tracker (GitHub, or Linear under `governor.acmm.issue_tracker: work_source`), and answers `{repo, tracker, team, items: [{criterion_id, level, action, issue_number, issue_url, identifier, reason, error, labels_missing}]}` with `action` `created`, `reuse`, `skip` or `failed` (with `error`) per row;
a `created` row filed without a label it was meant to carry names it in `labels_missing` ([#25113](https://github.com/hivecommons/hive/issues/25113))
