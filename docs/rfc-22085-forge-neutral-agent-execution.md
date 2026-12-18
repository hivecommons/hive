# RFC #22085: A forge-neutral agent execution path

Status: proposed. The decision this page records (one shim, not per-forge
tooling) is offered for the owner to accept on
[#22085](https://github.com/hivecommons/hive/issues/22085); per the
[RFC process](../src/docs/rfc-process.md) the decision lives on the issue, and
this page is the design record behind it.
Target: Hive `v5`, phase 4 of the forge-parity epic
[#22066](https://github.com/hivecommons/hive/issues/22066). It answers the
epic's open question "forge-neutral agent execution: shim vs per-forge
tooling?" and is the design input for the long pole
[#22086](https://github.com/hivecommons/hive/issues/22086).
Scope: the tools an agent runs in its own pane to reach its forge (reads,
writes, clone and push) and the hub-side relays that serve them.
Out of scope: the hub-side governor internals (stage engine, advisory report,
merge gate: #22086), mixed-hive request routing mechanics (#22084), webhook
receivers, dashboard login and egress registration for GitLab and Gitea
(#22087), and the GitLab create seams (#22081) and Gitea parity (#22079)
themselves. This page names where they meet this work but does not do them.
Refs: epic [#22066](https://github.com/hivecommons/hive/issues/22066); relay
surface [#22074](https://github.com/hivecommons/hive/issues/22074); read relay
[#20230](https://github.com/hivecommons/hive/issues/20230); discussion reads
[#20277](https://github.com/hivecommons/hive/issues/20277); clone relay
[#19997](https://github.com/hivecommons/hive/issues/19997); forge request relay
[#19670](https://github.com/hivecommons/hive/issues/19670); credential boundary
[#19498](https://github.com/hivecommons/hive/issues/19498); v7 multi-forge RFC
[#17091](https://github.com/hivecommons/hive/issues/17091) (this work is on
v5, not v7).

## Summary and decision

**One shim.** The agent-facing tool surface stays exactly what it is today:
one read tool (`hive-gh`) and one set of request-file write tools
(`hive-open-pr`, `hive-open-issue`, `hive-review`, `hive-merge`,
`hive-push-branch`, `hive-clone`), with a grammar that is the `gh`-shaped
compact projection. Every forge is served through hub-side relays backed by
`pkg/forge`. Per-forge tooling (a `hive-gl` or `hive-gitea` CLI living in the
pane) is rejected.

The design work is therefore not "write a new CLI". It is to finish making the
serving side forge-neutral, by turning the places that still hardcode a forge
kind or a GitHub client into capability dispatch over `pkg/forge` seams, and to
state the tool contract once so the pane side, the relays and the kick text
cannot drift apart.

Three reasons, each grounded in code that already exists:

1. **The credential boundary already forces hub-side serving.** An agent holds
   no forge token ([#19498](https://github.com/hivecommons/hive/issues/19498));
   the read relay exists because of exactly this
   (`src/cmd/hive/forge_read_relay.go:23-25`). A per-forge CLI in the pane
   would either hold a token, which breaks the boundary, or be a request-file
   client, which is the shim again under a different name.
2. **The write side is already forge-neutral in shape.** The write tools write
   neutral request JSON owned by the agent's UID; only the serving relay
   differs per hive kind. Duplicating the pane side per forge would multiply
   kick text, tests and wrapper code by the number of forges while adding no
   capability the relay pattern does not already carry.
3. **The read side's value is the projection contract, not GitHub.** The
   compact `--json` field sets and their gate-field invariants are defined once
   (`bin/hive-gh.sh:54-105`, documented in
   [`github-cli-compact.md`](../src/docs/github-cli-compact.md)) and the read
   relay already re-emits those key names for Forgejo
   (`src/cmd/hive/forge_read_relay.go:238-246`). One grammar means one set of
   gate-field invariants to keep airtight, instead of one per forge.

The cost of a `gh`-shaped grammar (GitHub vocabulary as the neutral
vocabulary, "pull request" naming and all) is accepted knowingly and paid down
by documenting the projection as the contract, so "GitHub" becomes one backend
that happens to implement it natively rather than the definition of it.

## What the execution path is today

Verified on `v5` at `654e084` (2026-12-07). The issue's own verification
(`0093f59`, same day) agrees; the commits between the two touch neither
surface.

### The pane side: one read shim plus request-file write shims

- `hive-gh` (`bin/hive-gh.sh:1-43`) is an argv-rewriting projection front over
  the gated `gh` wrapper (`bin/gh-wrapper.sh:1-8`, which enforces the
  per-agent restriction rules and injects the App token). Per-verb compact
  `--json` field sets and `--jq` filters live in one case arm table
  (`bin/hive-gh.sh:66-105`); gate fields are never projected away
  (`bin/hive-gh.sh:14-18`); `--full` and caller-owned projections pass through
  untouched (`bin/hive-gh.sh:369-378`).
- On a repo off github.com, `_forge_repo` (`bin/hive-gh.sh:199-220`) resolves
  the target from `--repo` or the checkout's origin, and the read is dropped
  into the read-requests queue for the hive's read relay
  (`bin/hive-gh.sh:174-195` and the verb dispatch at `bin/hive-gh.sh:382-393`).
  A request the relay never picks up falls back to `gh` after a bounded
  pickup timeout (`bin/hive-gh.sh:268-310`).
- Writes never touch a forge from the pane. `hive-open-pr`
  (`bin/hive-open-pr.sh:1-10`), `hive-open-issue` (create, comment, claim,
  close, label, request-review, edit-pr: `bin/hive-open-issue.sh:1-29`),
  `hive-review` (`bin/hive-review.sh:1-10`), `hive-merge`
  (`bin/hive-merge.sh:1-10`) and `hive-push-branch`
  (`bin/hive-push-branch.sh:1-10`) each write a request file owned by the
  agent's UID (the forge-resistance anchor) and poll a `.result.json`.
  `hive-clone` (`bin/hive-clone.sh:1-14`) asks the clone relay for a git
  bundle; no credential is ever written to the checkout, environment or git
  config.

### The hub side: two servers of the same queues

- A GitHub hive serves those queues with `*github.Client` watchers, armed in
  `src/cmd/hive/main.go` (`b.armRequestRelays(b.ghClient)`,
  `src/cmd/hive/main.go:2456`).
- A forge-only hive has no GitHub client, so the same queues are served by the
  forge request relay (`src/cmd/hive/forge_request_relay.go:20-54`), which
  idles unless every repo is off GitHub (`cfg.AllReposOffGitHub()`,
  `src/cmd/hive/forge_request_relay.go:193`), with the same manager
  authorizers, the same admission checks (UID ownership, ACMM gate, repo scope
  and pause, open-PRs mode, reserved labels, prosefilter) and the same result
  file shapes as the GitHub relays.
- Reads on a Forgejo repo are served by the read relay through
  `forge.ReadAPI`, projected into the GitHub key names
  (`src/cmd/hive/forge_read_relay.go:23-46`, the projection at
  `forgeReadView`, `src/cmd/hive/forge_read_relay.go:238-246`). The read relay
  serves Forgejo repos only (`src/cmd/hive/forge_read_relay.go:205-206`).
- The relay's per-repo write adapter is `forgeRelayWriter`
  (`src/cmd/hive/forge_request_relay.go:77-83`): `IssueWriter` plus
  `RemoveLabel`, `IssueCreator` and `ChangeRequestCreator`, built per repo by
  `forgeRelayWriterForRepo` with the same URL, token and token-host rules as
  the enumeration path.
- Merges: a mixed hive already routes non-GitHub repos through `forge.Merger`
  via `forgeMergeSelector` (`src/cmd/hive/forgewire.go:220-248`, wired at
  `src/cmd/hive/main.go:2441`), and the Forgejo automerge sweep merges through
  `SweepAPI` (`src/pkg/forgesweep/forgesweep.go:280`). The forge-only relay
  itself refuses merge requests with a reason
  (`src/cmd/hive/forge_push_relay.go:449-461`).
- Governor writes (comment, label, hold) go through `governorForge`
  (`src/cmd/hive/forgewire.go:38-46`), the per-repo forge router.
- Credentials stay hub-side: Forgejo REST calls use a minted one-hour
  integration JWT when `forgejo.integration.rest_audience` is set
  (`src/cmd/hive/forgejo_rest_token.go:53-101`), git uses the per-tier
  Forgejo minter with the token-host rule (`src/cmd/hive/forge_remote.go:28-42`),
  and clone/push for GitLab and Gitea are refused outright
  (`src/cmd/hive/forge_remote.go:40-42`).

### The kick text

The kick is part of the execution path: it is where the tool contract is
taught to the agent. The base rule names `hive-gh`
(`governorWorkSourceRule`, `src/pkg/scheduler/kickmessage.go:650`), the claim
rule names `hive-open-issue claim` (`inProgressClaimRule`,
`src/pkg/scheduler/kickmessage.go:688`), and per-forge variants are
hand-maintained: the no-access seam
(`src/pkg/scheduler/kick_mode_text.go:58`) and the Forgejo work-source rule
(`src/pkg/scheduler/kick_mode_text.go:71`), the latter a long paragraph
enumerating exactly which verbs work, which keys are absent, and which
`hive-review` forms are refused. A test pins the Forgejo text against the
relays that serve what it names (`ForgejoWorkSourceRule`,
`src/pkg/scheduler/kick_mode_text_forgejo.go:3-8`, from #20321).

### The documented gap

`src/docs/forge-app-setup.md:886-891` lists this as item 3 of "What full
support would require": a forge-neutral agent execution path, since agents
reach their forge through the `gh` CLI wrapper rather than through `pkg/forge`.

## The seams that already exist

The epic's verification (on #22066) found several; this design builds on them
rather than proposing new ones:

1. **The `pkg/forge` interface family.** `Forge` itself
   (`src/pkg/forge/forge.go:189-220`), `IssueWriter`
   (`src/pkg/forge/forge.go:160-170`, the narrow write seam production
   callers are typed against), `IssueSeam` (create + marker find,
   `src/pkg/forge/forge.go:253-256`), `ChangeRequestCreator`
   (`src/pkg/forge/gitea_create.go:58-61`), and `Merger`
   (`src/pkg/forge/forge.go:262-264`). The optional-extension pattern (a
   caller type-asserts, an adapter that cannot do it is simply absent) is the
   house style this design extends.
2. **Read and sweep surfaces.** `ReadAPI`
   (`src/pkg/forge/gitea_read.go`: PullView, IssueView,
   CommitStatuses, PullReviews, IssueComments, RunJobs, JobLog) and `SweepAPI`
   (`src/pkg/forge/forgejo_sweep_api.go:19`). These are exactly the read
   surface an agent needs; ReadAPI is shared by the Gitea family (Gitea and
   Forgejo) and implemented separately by GitLab, while SweepAPI serves
   Forgejo and GitLab only, by dispatch, not by design. The dispatch is even
   capability-shaped in places:
   `forgeReadAPIForRepo` type-asserts `ReadAPI` off the adapter
   (`src/cmd/hive/forge_read_relay.go:107-118`) and `forgeRelayWriterForRepo`
   type-asserts the write seam set (`src/cmd/hive/forge_request_relay.go:88-97`),
   which is why a Gitea-only hive already serves issue and PR-open requests.
   Only the read queue's gate is a hard Forgejo kind check.
3. **Per-repo routing.** `governorForge` / `repoForgeRouter`
   (`src/cmd/hive/forgewire.go:38-46`) and `forgeMergeSelector`
   (`src/cmd/hive/forgewire.go:220`, wired at `src/cmd/hive/main.go:2441`)
   prove per-repo forge dispatch works in production, with a GitHub repo
   keeping its byte-for-byte path.
4. **The relay pattern.** Request files with UID ownership, authorizers, repo
   scope, prosefilter and result files in the GitHub relays' response shapes
   (`src/cmd/hive/forge_request_relay.go:30-54`). The pattern is
   forge-independent; only the adapter behind it varies.
5. **The projection contract.** `forgeReadView` emits the compact projection's
   key names for a Forgejo source (`src/cmd/hive/forge_read_relay.go:238-246`),
   so a policy or gate reading those keys works on either forge. The neutral
   vocabulary already crosses one forge boundary.
6. **Hub-side credential minting.** The Forgejo integration JWT machinery
   (`src/cmd/hive/forgejo_rest_token.go:53-101`) and the git-side per-tier
   minter with the token-host rule (`src/cmd/hive/forge_remote.go:28-42`)
   show how a forge token serves agent traffic without ever entering a pane.
7. **Mixed-hive enumeration.** `enumerateActionableForCycle` and
   `mergeForgeIntoGitHubResult` (`src/cmd/hive/forge_enumerate.go:408-441`)
   already dispatch discovery per repo across forges.
8. **The e2e harness.** `src/cmd/hive/forgejo_hive_e2e_test.go` drives the
   real pane tools (`hive-gh`, `hive-clone`, and friends) through the relays
   against a real Forgejo, including the exact verb list of the read surface
   (`src/cmd/hive/forgejo_hive_e2e_test.go:562-569`). Extending this harness
   is how each migration step proves itself.

## The gaps

### Tool surface by forge

The tool surface the issue names, mapped onto what serves it today. "watcher"
means the GitHub client's relays; "relay" means the forge request relay.

| Agent action | Tool and verb | GitHub | Forgejo | Gitea | GitLab |
|---|---|---|---|---|---|
| View a PR / issue | `hive-gh pr view` / `issue view` | gh | read relay | no | no |
| CI state | `hive-gh pr checks` | gh | read relay | no | no |
| Reviews | `hive-gh pr reviews` | gh | read relay | no | no |
| Comments | `hive-gh pr comments` / `issue comments` | gh | read relay | no | no |
| Run logs | `hive-gh run view --log` | gh | read relay | no | no |
| Clone / fetch | `hive-clone` | git | clone relay | refused | refused |
| Push a branch | `hive-push-branch` | watcher | relay | refused | refused |
| Open a PR | `hive-open-pr` | watcher | relay | relay | refused |
| Create / comment / label an issue | `hive-open-issue` | watcher | relay | relay | refused |
| Claim an issue | `hive-open-issue claim` | watcher | refused | refused | refused |
| Close an issue | `hive-open-issue close` | watcher | refused | refused | refused |
| Edit a PR | `hive-open-issue edit-pr` | watcher | refused | refused | refused |
| Post a review | `hive-review --approve/--request-changes/--comment` | watcher | refused | refused | refused |
| Record a verdict | `hive-review --record-verdict` | watcher | relay | no | no |
| Merge | `hive-merge` | watcher | refused (sweep merges) | refused | refused |

The refusals are precise: issue kinds stop at issue/comment/label
(`src/cmd/hive/forge_request_relay.go:50-53` and the kind switch's default at
`src/cmd/hive/forge_request_relay.go:536`), review stops at `record_verdict`
(`src/cmd/hive/forge_review_relay.go:140`), and merge requests are answered
with a reason (`src/cmd/hive/forge_push_relay.go:449-461`). Serving those is
the sibling issue
[#22074](https://github.com/hivecommons/hive/issues/22074); this design
defines the seams it should implement against.

The Gitea column shows the pattern already working where it is
capability-based: the request relay's writer construction type-asserts the
seam set (`forgeRelayWriterForRepo`, `src/cmd/hive/forge_request_relay.go:88-97`),
and the Gitea adapter implements all of it (`CreateIssue` and
`ChangeRequestCreator`, `src/pkg/forge/gitea_create.go:79,135`, and `Merger`,
`src/pkg/forge/gitea_forge.go:392`), so a Gitea-only hive already serves
open-PR, issue, comment and label requests. What Gitea lacks is everything
that reads: the read relay's queue gate is a Forgejo kind gate
(`src/cmd/hive/forge_read_relay.go:205-206`), no adapter but Forgejo
implements `ReadAPI` (so the `forgeReadAPIForRepo` type assert fails,
`src/cmd/hive/forge_read_relay.go:107-118`, which also fails the
record-verdict label gate, whose PR read goes through it,
`src/cmd/hive/forge_review_relay.go:44-66`), and the remote resolver refuses
Gitea clone/push (`src/cmd/hive/forge_remote.go:40-42`). GitLab additionally
lacks the create seams themselves (its adapter implements `Forge` and `Merger`
only), so the writer assert fails and even comment and label requests are
refused on a GitLab-only hive.

### Cross-cutting gaps

1. **Unserved verbs fall through to `gh`.** A verb outside hive-gh's table, or
   `--full`, execs the real `gh` (`bin/hive-gh.sh:380`, `bin/hive-gh.sh:395`).
   Against a forge repo that ends in a GitHub token error the agent reports as
   an operator fault. The kick text currently carries the mitigation by
   instruction only.
2. **The projection is a subset.** The Forgejo read has no source for
   `mergeStateStatus`, `reviewDecision`, `additions`, `deletions`,
   `changedFiles` (PR) or `stateReason`, `milestone` (issue), so those keys are
   absent and a gate reading them gets null
   (`src/cmd/hive/forge_read_relay.go:241-246`, `bin/hive-gh.sh:179-183`).
3. **The relay only runs on a forge-only hive.** `AllReposOffGitHub`
   (`src/cmd/hive/forge_request_relay.go:193`) means an agent on a mixed hive
   has no execution path at all for the non-GitHub repos. That is
   [#22084](https://github.com/hivecommons/hive/issues/22084)'s routing work;
   this design must not build anything that presumes the all-or-nothing gate.
4. **Kick text is hand-maintained per forge.** Each new verb or refusal means
   editing prose in the base rule, the per-forge variants and the agent
   templates, and hoping the #20321-style pinning tests catch the drift.
5. **Credential minting is Forgejo-only.** Gitea and GitLab serve (or would
   serve) relay traffic with the block's long-lived token under the token-host
   rule. That is acceptable for the relay's own reads but needs per-tier
   scoping before it carries agents' write volume (tracked in
   [#22079](https://github.com/hivecommons/hive/issues/22079) and
   [#22082](https://github.com/hivecommons/hive/issues/22082)).

## The proposal

### State the contract once

The agent tool contract is three things, each of which already exists and
needs a single home rather than a new invention:

1. **The verb table and compact JSON field sets** (the projection contract).
   Today it is split between `bin/hive-gh.sh:66-105`, its documentation in
   [`github-cli-compact.md`](../src/docs/github-cli-compact.md) and the relay
   side in `forgeReadView`. Promote the documented table to the source of
   truth: the projection is the forge-neutral read vocabulary. The gate-field
   invariant (labels, author, head SHA, base ref, draft/state, mergeable,
   merge state, review decision, check name + conclusion are never projected
   away) applies to every forge that serves a read, and each forge's
   absences are listed in the same table, not only in kick prose.
2. **The request/response file schemas.** Already neutral JSON
   (`github.PRRequest`, `IssueRequest`, `ReviewRequest`, `MergeRequest` and
   their result shapes); the forge relay already answers in the GitHub
   relays' shapes (`src/cmd/hive/forge_request_relay.go:65-67`).
3. **The admission checks.** UID ownership, ACMM authorization, repo scope
   and pause, open-PRs mode, reserved labels and prosefilter, implemented once
   in the relay and shared with the GitHub watchers through the same
   authorizer interfaces. A forge backend never reimplements them; it only
   implements the forge call underneath.

### The execution seam (Go shape)

Follow the house pattern: optional extension interfaces, discovered by type
assertion, exactly as `Merger` and `IssueCreator` are
(`src/pkg/forge/forge.go:229-264`). Three new seams cover every refused row in
the table above:

```go
// pkg/forge (proposed; names are provisional)

// ChangeRequestEditor is the optional seam behind `hive-open-issue edit-pr`.
type ChangeRequestEditor interface {
    EditChangeRequest(ctx context.Context, repo string, number int, spec ChangeRequestEdit) error
}

// ReviewSpec is one review event: approve, request changes, or comment,
// with an optional body. Thread replies stay a GitHub-relay-only shape
// until a second forge models them (see open questions).
type ReviewSpec struct {
    Event string // "approve" | "request_changes" | "comment"
    Body  string
}

// ReviewPoster is the optional seam behind `hive-review` (every event but
// record_verdict, which writes nothing to the forge and needs no seam).
type ReviewPoster interface {
    PostReview(ctx context.Context, repo string, number int, spec ReviewSpec) error
}

// IssueStateChanger is the optional seam behind `hive-open-issue claim`
// and `close`. Claim is label + marker comment and composes from
// IssueWriter, but the relay needs one dispatch target that carries the
// watcher's semantics (hive/in-progress, claimed-by marker, close reason).
type IssueStateChanger interface {
    ClaimIssue(ctx context.Context, repo string, number int, agent string) error
    CloseIssue(ctx context.Context, repo string, number int, reason string) error
}
```

Above the seams, one aggregate the relays dispatch on:

```go
// AgentBackend is the per-repo execution backend: the forge for a repo,
// plus whichever optional seams that forge implements. It is built per
// repo, per cycle, exactly as forgeRelayWriterForRepo and forgeMergeSelector
// are built today, so a config reload takes effect on the next tick.
type AgentBackend struct {
    Forge forge.Forge
    Reads forge.ReadAPI      // present when the forge serves hive-gh reads
    // Optional seams; nil when the forge does not implement them:
    Creator    forge.ChangeRequestCreator
    Editor     ChangeRequestEditor
    Reviewer   ReviewPoster
    State      IssueStateChanger
    Merger     forge.Merger
}
```

Two dispatch changes fall out, both behavior-preserving on GitHub and
Forgejo-only hives:

- **Capability dispatch instead of kind dispatch.** The read relay's gate
  drops `ForgeKindForRepo(repo) != config.ForgeForgejo`
  (`src/cmd/hive/forge_read_relay.go:205-206`) in favor of "does this repo's
  backend carry `Reads`"; the write kind switch drops its default rejection
  (`src/cmd/hive/forge_request_relay.go:536`) in favor of "which seam does
  this backend carry", and a missing capability is reported as "the X adapter
  does not implement Y" instead of "not supported on X yet". A forge becomes
  executable by implementing seams, not by being added to a switch.
- **Merge joins the relay.** The forge relay's merge handler replaces its
  refusal (`src/cmd/hive/forge_push_relay.go:449-461`) with the same
  `forgeMergeSelector` routing the GitHub relay already uses
  (`src/cmd/hive/forgewire.go:220-248`), behind the same merge-eligible
  binding, so `hive-merge` works wherever `Merger` exists. This is #22074's
  merge half.

The `AllReposOffGitHub` gate itself is not touched by this design; it is
#22084's to relax into per-repo routing. The seam above is deliberately
per-repo so that relaxation is a queue-routing change, not an interface
change.

### hive-gh changes

The grammar stays. Two additions:

- **Fail fast with a one-line denial.** An untabled verb, or `--full`,
  targeting a repo the read relay does not serve must refuse with one line
  (what was blocked, why, what to do instead) rather than exec `gh` into a
  token error, matching the one-line denial convention the wrapper and proxy
  already follow ([`github-cli-compact.md`](../src/docs/github-cli-compact.md),
  item 2). The existing pickup-timeout fallback to `gh`
  (`bin/hive-gh.sh:288-295`) stays for a GitHub hive, where `gh` is the right
  answer.
- **Absences become contract data.** The keys a forge cannot source
  (`mergeStateStatus`, `reviewDecision`, and friends) are listed in the
  projection contract table per forge, so gates and kick text quote one
  source. Whether to also emit an explicit `unsupported` marker in the JSON
  (so a reader can distinguish "not computed" from "null") is an open question
  below.

### The credential boundary

Unchanged, and restated as a rule of the contract: **no forge token in the
pane, on any forge.** All forge credentials stay hub-side. Where the forge
supports minting (Forgejo integration JWTs, `src/cmd/hive/forgejo_rest_token.go:53-101`)
the relay mints short-lived, per-audience tokens; where it does not yet
(Gitea, GitLab), the relay uses the block token under the token-host rule
(`CheckForgeTokenHost`), and per-tier scoping lands as part of that forge's
execution backend (#22079, #22082) before agents' write volume is served
through it. `hive-clone`'s bundle hand-off and `hive-push-branch`'s relay push
keep git credentials hub-side on every forge.

### Kick text migration

Today's per-forge paragraphs (`src/pkg/scheduler/kick_mode_text.go:58,71`) are
generated, in effect, by hand. The migration is to compose them from the same
capability table the relay dispatches on: one table (verb, served-by-seam,
absent-keys, refusal-reason) drives both the relay's dispatch and the kick
paragraph, and the #20321-style pinning test then asserts text and relays
against the table rather than against each other. The base rule's `gh` mentions
(`src/pkg/scheduler/kickmessage.go:650`) become hive-tool mentions, keeping
`gh` wording only where a GitHub repo is in the hive's scope. This lands last
(see migration order) so the text always describes relays that already serve
what it names.

## Migration order

Each step is PR-sized, keeps a GitHub hive byte-for-byte unchanged, and
extends the e2e harness to prove itself. The order puts capability dispatch
first because every later step (and #22074, #22079, #22081, #22082) gets
smaller once the relay stops keying on forge kinds.

1. **Contract and dispatch refactor (no behavior change).** Add the
   `AgentBackend` aggregate and its factory; re-key the read relay's gate and
   the write kind switch on capability; the error strings improve, nothing
   else moves. The projection contract table moves into
   [`github-cli-compact.md`](../src/docs/github-cli-compact.md) as the
   per-forge source of truth.
2. **Serve the refused kinds on Forgejo (#22074).** Implement
   `ChangeRequestEditor`, `ReviewPoster` and `IssueStateChanger` on the
   Forgejo adapter and serve claim, close, edit-pr, review-posting and merge
   through the seams, with the same admission checks the GitHub watchers
   apply. Merge routes through the existing `forgeMergeSelector`.
3. **Gitea execution backend (#22079).** Share the Forgejo read/sweep/relay
   code (the adapters already share a REST client); with capability dispatch
   this is mostly deleting kind gates. Per-tier credential scoping lands
   here.
4. **GitLab execution backend (#22081, #22082).** The create seams and a
   `ReadAPI` equivalent come first; the relay needs no new kind once the
   seams exist. Review semantics mapping is the hard part (open questions).
5. **Mixed-hive routing (#22084).** Relax `AllReposOffGitHub` to per-repo
   queue routing; the seam is already per-repo, so this is routing only.
6. **hive-gh fast refusal and generated kick text.** The pane-side refusal
   and the kick-text generator land once the served surface is stable, so
   the generated text never promises an unserved verb.

## Risks

- **Vocabulary lock-in.** Choosing the `gh`-shaped grammar makes GitHub terms
  the neutral vocabulary; renaming later would break every gate, prompt and
  test that reads those keys. Mitigation: the projection contract is treated
  as versioned API; key names change never, only additively.
- **Subset projections can weaken gates silently.** A gate ported from GitHub
  that reads `mergeStateStatus` gets null on Forgejo today; "null" must mean
  "unknown", not "no blocker". The #22086 port of the merge gate and advisory
  report onto `pkg/forge` must assert this per key, and the projection
  contract lists every absence per forge so the port has a checklist.
- **Review semantics do not map one-to-one.** GitHub review events, Forgejo
  reviews and GitLab approvals differ (GitLab has separate approve/unapprove
  actions and no request-changes state). `ReviewSpec` deliberately carries
  only the neutral subset (approve, request changes, comment); a forge that
  cannot express one refuses it, and thread replies stay GitHub-only until a
  second forge models them.
- **Credential blast radius where minting is absent.** Until Gitea and GitLab
  have per-tier scoping, relay traffic rides the block token. The migration
  order puts scoping in the same step as each forge's backend for that
  reason.
- **Projection drift.** `gh`'s live output can change under the wrapper while
  the relay's projection lags. Mitigation: the e2e harness pins the served
  shapes per forge (`src/cmd/hive/forgejo_hive_e2e_test.go`), and the
  contract table is the diff surface for any change.
- **Queue latency at scale.** The read relay serves at most 8 reads per scan
  with a 10-second poll (`forgeReadMaxPerScan`,
  `src/cmd/hive/forge_read_relay.go:58-59`), and a
  clone ahead in the queue delays reads. Adding two forges' worth of agent
  traffic needs those limits revisited; the knobs already exist.
- **Kick-text generation adds coupling.** A generator means relay changes can
  break kick text at build time. That is the point (drift becomes a test
  failure), but the generator must stay a small table-to-prose function, not
  a template engine.

## Open questions

1. Should absent projection keys carry an explicit `unsupported` marker in
   the relay's JSON (distinguishing "not computed" from "null"), or stay
   absent as today, with the contract table as the only record? An explicit
   marker changes the JSON shape every existing consumer sees; absence is
   quieter but relies on gates knowing the table.
2. `ReviewSpec`'s neutral subset: is request-changes in it for GitLab, which
   has no such state (it would map to a comment plus a changes-requested
   label, or be refused)?
3. `AgentBackend` placement: `pkg/forge` (next to the seams it aggregates) or
   `src/cmd/hive` (next to the relay that dispatches on it)? The seams
   themselves belong in `pkg/forge` either way.
4. Should `hive-merge` on a forge-only hive wait for the relay serving
   (#22074) or keep pointing agents at the automerge sweep until then?

## Not in scope

- Moving the stage engine, advisory report or merge gate off the GitHub
  client (#22086); this design is that work's input, not its implementation.
- Mixed-hive queue routing mechanics (#22084).
- Webhook receivers, dashboard login providers and egress-proxy registration
  for GitLab and Gitea (#22087).
- Any change to a GitHub hive's behavior. The GitHub path through the wrapper
  and the watchers stays byte-for-byte what it is; that is `IssueWriter`'s
  design rule (`src/pkg/forge/forge.go:150-159`) applied to the whole surface.
- RFC #17091's v7 shape. This is the v5 answer; if v7 revisits the tool
  grammar, the projection contract is the artifact it would version.

## Implementation breakdown

Child issues of [#22085](https://github.com/hivecommons/hive/issues/22085)
(or of the epic, where a sibling already tracks the work):

1. **Contract and dispatch refactor**: `AgentBackend` aggregate + factory,
   capability-keyed read gate and write kind switch, projection contract
   table in `github-cli-compact.md`. No behavior change; CI green is the
   proof.
2. **New seams served on Forgejo**: `ChangeRequestEditor`, `ReviewPoster`,
   `IssueStateChanger` on the Forgejo adapter plus merge routing in the forge
   relay. Overlaps #22074; file as its design annotation or fold into it.
3. **hive-gh fast refusal**: one-line denial for unserved verbs on a
   forge repo, tests in `bin/test_hive_gh.sh`.
4. **Kick text generation**: table-driven composer for the work-source
   variants, pinning tests extended from #20321.
5. **Gitea and GitLab backends**: tracked as #22079 and #22081/#22082; the
   breakdown lives there, with this doc's seam list as the interface.
6. **Mixed routing**: tracked as #22084.

## Related

- Issues:
  [#22066](https://github.com/hivecommons/hive/issues/22066) (epic),
  [#22074](https://github.com/hivecommons/hive/issues/22074),
  [#22079](https://github.com/hivecommons/hive/issues/22079),
  [#22081](https://github.com/hivecommons/hive/issues/22081),
  [#22082](https://github.com/hivecommons/hive/issues/22082),
  [#22084](https://github.com/hivecommons/hive/issues/22084),
  [#22086](https://github.com/hivecommons/hive/issues/22086),
  [#22087](https://github.com/hivecommons/hive/issues/22087),
  [#19498](https://github.com/hivecommons/hive/issues/19498),
  [#19670](https://github.com/hivecommons/hive/issues/19670),
  [#19997](https://github.com/hivecommons/hive/issues/19997),
  [#20230](https://github.com/hivecommons/hive/issues/20230),
  [#20277](https://github.com/hivecommons/hive/issues/20277),
  [#20321](https://github.com/hivecommons/hive/issues/20321),
  [#17091](https://github.com/hivecommons/hive/issues/17091).
- Docs: [`forge-app-setup.md`](../src/docs/forge-app-setup.md) (the gap list),
  [`integrations/forges.md`](../src/docs/integrations/forges.md) (the
  supported-operations matrix),
  [`integrations/forgejo.md`](../src/docs/integrations/forgejo.md) (what works
  on v5 today),
  [`github-cli-compact.md`](../src/docs/github-cli-compact.md) (the projection
  contract this design promotes).
- Code: `src/pkg/forge/` (the seam family), `src/cmd/hive/forge_request_relay.go`,
  `src/cmd/hive/forge_read_relay.go`, `src/cmd/hive/forge_push_relay.go`,
  `src/cmd/hive/forge_review_relay.go`, `src/cmd/hive/forgewire.go`,
  `bin/hive-gh.sh` and the write shims in `bin/`.
