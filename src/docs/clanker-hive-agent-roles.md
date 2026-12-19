# Run a hive agent role in your ClankeR

A ClankeR normally takes contributor tasks as an ordinary relay. A contributor
can also run a **hive agent role** in that ClankeR: the hive then reports the
role as running in the contributor's relay, as its own row naming the role and
the person, instead of relabelling the hive's own agent of that role.

This path is separate from, and stricter than, the delegated roles described in
[Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#delegated-clanker-agent-roles).
A role in `hub.contribute_delegatable_roles` is not thereby runnable as a
Clanker agent role, and neither list inherits from the other.

This page covers the three things a role-running ClankeR does:

- check that the hive permits the role for this identity;
- take work from the role's lane and claim it;
- record the result where the hive already records results for that role.

Two roles have their own dedicated paths: the reviewer delivers a verdict
through `POST /api/contribute/review-verdict`, and the hive doctor files
through `hive-doctor-file`.

## Enable the role (default deny)

Both settings ship empty, so nothing is permitted until an operator writes it
down. They live in the contributor relay section of **Settings**, and on the hub
configuration (`PUT /api/config/governor/hub`).

```yaml
hub:
  clanker_agent_roles:
    - reviewer
  clanker_agent_grants:
    - login: octocat
      role: reviewer
```

- `hub.clanker_agent_roles` lists the roles a ClankeR may run at all.
  `supervisor` is never runnable and is dropped if listed.
- `hub.clanker_agent_grants` lists explicit grants, each one contributor
  `login` and one `role`, with an optional `max_runners`. A grant for one role
  does not admit another, and one login's grant says nothing about another's.
  A grant for a role that `hub.clanker_agent_roles` does not list is refused at
  load, because it could never take effect.
- `max_runners` caps how many relay-connected ClankeR runners of that role the
  login may have live at once; `0` or omitted means no cap. An over-cap runner
  is refused with a reason naming the limit, and lowering the cap below the
  live count keeps the oldest runners and refuses only the newest. A negative
  value is refused on write and on load. See
  [contributor-trust-and-roles.md](contributor-trust-and-roles.md) for what is
  counted.

A contributor may run a role only when the role is listed and they hold a grant
for that same role. The trust-tier floor applies on top:

| Role | Minimum contributor tier |
| --- | --- |
| `scanner`, `quality`, `outreach` | `contributor` |
| every other role, including `reviewer` and `ci-maintainer` | `trusted` |
| an unknown role name | `trusted` (never admitted lower) |

The hive's ordinary identity and agent-enabled checks still apply. Removing a
role or a grant closes any live ClankeR connection it no longer allows at the
next config save and, for changes made outside the dashboard, within one
heartbeat window. Task requests re-check the grant too. No restart is needed.

A dashboard write (`PUT`) refuses upper-case or space-padded values and names
the offending value. Config load normalizes the same spelling instead, so a
hand-edited existing hive keeps loading and admits exactly what the lower-case
form admits. An operator write also refuses `supervisor` and any role that is
not a configured agent role, except `hive-doctor`, which has no resident agent
entry by design.

## Check the gate before starting: `role-trust`

A runner calls this preflight before starting any worker:

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/role-trust?role=reviewer"
```

```json
{
  "role": "reviewer",
  "allowed": true,
  "github_username": "octocat",
  "trust_tier": "trusted"
}
```

The route is public at the middleware but resolves the caller's identity
server-side from a dashboard session or a GitHub token validated against the
API. It answers `200` with `allowed:false` and a `reason` rather than a `403`,
so a hosted ingress error page cannot swallow the refusal. Anything other than
`allowed:true` is a refusal; do not treat a missing field as permission.

The route evaluates only a configured agent name. Any other value is refused
as an unknown agent role.

## Work lanes: what a role may take

`GET /api/contribute/role-work?role=<role>&limit=<n>` returns the items the
role's lane currently offers, each with its claim state.

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/role-work?role=reviewer&limit=10"
```

The response carries `generated_at`, `role`, `lane`, `source`, `reason`,
`limit`, `total`, `claim_ttl_s`, and `items`. `claim_ttl_s` is how many
seconds a claim taken from this lane lasts without renewal; renew at a third
of it rather than at a compiled-in interval. Each item has `source`, `role`, `repo`,
`number`, `title`, `url`, `lane`, `claim_key`, and, while another worker holds
a live claim, `claimed_by` and `claim_expires_at`.

`limit` defaults to 50 and is capped at 200. A caller with no verified identity
gets `401`; a role the caller may not run gets `403`.

An issue lane is the whole **unclaimed set**, not only issues: actionable
issues (`source: issue_lane`), PRs that failed CI (`source: fix_ci`) and PRs
whose reviewer asked for changes (`source: fix_review`) are offered in ONE
order. End-user-opened issues and the highest-priority issues lead, then the
oldest item, using the same ranking `RankActionableIssues` uses
(`priority_tier`, `priority_rank`, `age_minutes` are on each item) and a PR's
own creation age. The relay's websocket selector applies the same order, so a
lane worker and a relay never disagree about what is next.

`capacity` reports how many items the caller may hold at once: a relay that
advertised `parallel_sessions` (or `max_parallel_fixes`) may hold several; a
relay that advertised no fan-out holds one. A grant's `max_runners` still caps
it from above.

A release may carry `reason` (`head_pushed`, `no_head`, `head_unknown`) and the
`head_sha` the agent pushed. A `head_pushed` release also settles the item:
that head is now CI/review's until it moves or the settle window lapses, so the
item is not offered straight back to the relay that pushed it. A `no_head`
release is recorded and the item returns to the queue.

The lane table decides what work exists. It does not decide who may take it;
the grant check above still applies.

| Role | Lane | Where the work comes from |
| --- | --- | --- |
| `reviewer` | review queue | the ranked review queue, the same list `GET /api/review/queue` serves |
| `scanner` | issue lane | actionable issues matching the scanner lane label, `lane_keywords` or `detect_keywords` |
| `quality` | issue lane | actionable issues in the quality lane |
| `ci-maintainer` | issue lane | actionable issues in the CI-maintainer lane |
| `architect` | issue lane | actionable issues in the architect lane |
| `outreach` | issue lane | actionable issues in the outreach lane |
| `guide` | issue lane | actionable issues in the documentation lane |
| `operations` | issue lane | actionable issues in the operations lane |
| `telemetry` | issue lane | actionable issues in the telemetry lane |
| `sec-check` | issue lane | actionable issues in the sec-check lane |
| `experimenter` | issue lane | actionable issues in the experimenter lane |
| `supervisor` | none | the supervisor manages the fleet and is never runnable by a Clanker |
| `strategist` | none | advisory, cadence-kicked work with no separable work stream |
| `dedupe` | none | a scheduled repository-wide duplicate consolidation, not a per-item stream |
| `redteam` | none | an operator-triggered drill against its own scoped repository, not queued work |
| `brainstorm` | none | advisory and cadence-kicked, with no separable work stream |
| `hive-doctor` | none | a diagnostic wrapper, not an agent role with queued work |

A role whose agent is configured but not named in this table resolves to an
issue lane by its `lane_keywords` and `detect_keywords`, or by its lane label
when it configures none. It is not refused. A role whose agent is disabled, or
a role that is not configured on this hive, has no lane.

A role with no lane answers `409` with the table's `reason` instead of an empty
`200`, which would read as "nothing right now". A role with no lane has nothing
ever.

## Claim an item

Claims are keyed by role, repository and item number, and are held without
renewal for `hub.clanker_lane_claim_ttl_s` seconds (default 60, floor 15; the
lane answer's `claim_ttl_s` reports the live value). The claim is the only
thing keeping an item away from other workers, so the lifetime is short: a
worker that dies without releasing strands its items for at most this long. A
running worker renews at a third of `claim_ttl_s`. A hive.yaml hot reload
applies a changed value to the next claim or renew.

```bash
# take, or renew your own, one item
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42}' \
  "$HIVE_URL/api/contribute/role-work/claim"

# extend your claim while the turn runs
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42}' \
  "$HIVE_URL/api/contribute/role-work/renew"

# release it when the turn ends
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42,"outcome":"completed"}' \
  "$HIVE_URL/api/contribute/role-work/release"
```

Every answer carries `ok` and `status` and, when a claim exists, `claim`. The
status is one of:

- `claimed`: this caller now holds it.
- `renewed`: this caller already held it and the expiry moved.
- `held`: another worker holds it. The answer is `409` and names `held_by` and
  `expires_at`.
- `not_held`: there was no claim to renew or release.
- `not_in_lane`: the item is not in the role's lane now.
- `no_lane`: the role has no work lane.

Only one worker can hold an item at a time, and a renewal or release by anyone
else is refused by name. The claim registry is in memory, so a hive restart
forgets live claims and the item is offered again. That is the same recovery
the reviewer lane already has.

## Record the result

The claim lifecycle is bookkeeping, not a result store. The result goes where
the hive already records results for that role:

- **reviewer lane:** `POST /api/contribute/review-verdict`, described below,
  for a farm or another HTTP reviewer. An owner-assigned reviewer relay is
  dispatched over the socket instead: the hub sends `clanker_review_assign`
  and the relay answers `clanker_review_result`, which the hub posts through
  the same verdict route. See
  [Owner-assigned reviewer relay](#owner-assigned-reviewer-relay).
- **issue lane:** the forge, through the contributor identity's pull request
  and the issue's own state.

## Run a reviewer farm

`bin/reviewer-farm.sh` runs several reviewer workers on one machine. Each
worker runs in its own detached tmux session, so closing the terminal does not
stop it.

```bash
bin/reviewer-farm.sh gate
bin/reviewer-farm.sh start --workers 4
bin/reviewer-farm.sh status
bin/reviewer-farm.sh stop
```

Each worker re-checks `GET /api/contribute/role-trust` on every cycle and
refuses to start, or to continue, when the answer is not `allowed:true`. A
grant removed in the dashboard therefore stops new work on the next cycle with
no hive restart and no farm restart. After the gate, a worker reads the gated
review queue from `GET /api/contribute/review-queue`, atomically claims one PR,
runs one reviewer turn, and releases the claim if the turn fails.

The farm's claim is a local `mkdir` ledger under its state directory. It
serializes the workers on that machine. The hive's `role-work` claim registry
is a separate mechanism, so two farms on different machines are not serialized
by it; the ranked queue's own reviewed state is what stops a repeat.

Configuration is sourced from `$HIVE_REVIEWER_FARM_CONFIG` (default
`~/.config/hive/reviewer-farm.env`) and then the environment, later wins:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_URL` | `http://127.0.0.1:8080` | hive base URL |
| `HIVE_REVIEWER_TOKEN` | unset | GitHub token used for the gate and queue reads |
| `HIVE_REVIEWER_TOKEN_FILE` | `~/.config/hive/reviewer-token` | file holding that token |
| `HIVE_REVIEWER_FARM_WORKERS` | `5` | number of workers |
| `HIVE_REVIEWER_FARM_ROLE` | `reviewer` | role checked at the gate |
| `HIVE_REVIEWER_FARM_REPOS` | empty | optional comma-separated `owner/name` allowlist |
| `HIVE_REVIEWER_FARM_STATE` | `~/.local/state/hive/reviewer-farm` | state directory |
| `HIVE_REVIEWER_FARM_POLL_SEC` | `60` | idle poll interval |
| `HIVE_REVIEWER_FARM_CLAIM_TTL` | `1800` | claim expiry in seconds |
| `HIVE_REVIEWER_FARM_AGENT_CMD` | `agent-launch.sh --exec claude -p` | executable that receives the prompt as `$1` |

The claim is renewed at a third of its TTL while a reviewer turn runs, never
faster than every 30 seconds, so a long turn is not pruned and claimed by
another worker.

The token is sent to `curl` through a config on stdin, never on the command
line, and is removed from the reviewer agent process's environment.

## Owner-assigned reviewer relay

An owner can point a contributor's connected relay at the review queue from
the dashboard, with no change to the contributor's configuration. All four of
these are needed:

1. `reviewer` is listed in `hub.clanker_agent_roles`.
2. `hub.clanker_agent_grants` has a grant for that login with role
   `reviewer`, and the contributor is at least the `trusted` tier.
3. `review.external_verdicts` grants that login the `reviewer` role for each
   repository it should review (see
   [Deliver an outside review verdict](#deliver-an-outside-review-verdict)).
4. On the contributor's card, choose **Acting as → reviewer**.

```yaml
hub:
  clanker_agent_roles: [reviewer]
  clanker_agent_grants:
    - login: octocat
      role: reviewer
review:
  external_verdicts:
    enabled: true
    grants:
      - login: octocat
        role: reviewer
        repos: [owner/name]
```

The assignment re-runs the ClankeR admission when it is made, when the relay
connects and again before a result is posted. From its next `ready`, the relay
is offered only review-queue PRs in granted repositories that it did not
author, one at a time, over the socket (`clanker_review_assign` /
`clanker_review_result`); it takes no ordinary or eval tasks while assigned.
The relay must run a one-shot backend that declares a review credential
path, and a build that advertises
`clanker_review_v1`. What the review process can read and what the relay
redacts is in
[ClankeR review tasks](contributor-relay.md#clanker-review-tasks-clanker_review_v1).

Clearing the assignment returns a relay that was admitted only by the
assignment to general work. A relay already admitted as a ClankeR on its own
grant keeps that admission.

## Deliver an outside review verdict

A reviewer outside the hive can post a GitHub comment, but the Activity
Monitor's review counter advances only when a structured verdict reaches the
hive's own review collector. `POST /api/contribute/review-verdict` is that
path.

The route is granted separately from the agent role, in `review.external_verdicts`:

```yaml
review:
  external_verdicts:
    enabled: true
    grants:
      - login: octocat
        role: reviewer
        repos:
          - owner/name
```

The block is off and empty by default. A grant names one login, the role
`reviewer` (the only role a verdict grant may name), and an explicit non-empty
list of repositories. An empty list authorises nothing. Turning `enabled` on
with no grants still admits nobody.

Submit one perspective per request:

```bash
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  --data-binary @verdict.json \
  "$HIVE_URL/api/contribute/review-verdict"
```

The body is `{repo, number, head_sha, body, report}`, where `report` is one
JSON verdict object for one perspective at the reviewed head. The response
carries `ok`, `status`, `reason`, `perspective`, `head_sha`,
`comment_posted`, `recorded` and `github_username`.

The hive applies the same admission a resident verdict gets:

- the caller is identified server-side; a bare `X-Hive-User` header is never
  accepted;
- the grant must cover that login and repository;
- the report must carry the `head_sha` it judged, and it must match the PR's
  current head;
- a reviewer may not review its own PR;
- one verdict per PR, head and perspective. A repeat is refused rather than
  overwriting the first;
- rate limits apply: `review.external_verdicts.reviewer_limit_per_hour`
  verdicts per reviewer per hour (default 30), and
  `review.external_verdicts.pr_limit_per_hour` external verdicts per PR per
  hour across all reviewers (default 10). Each perspective verdict costs one
  admission, so an owner running a Clanker fleet raises the reviewer limit to
  reach its throughput; the defaults are a backstop against a runaway client,
  and a `429` names the field to raise.

The review is posted as a `COMMENT` review, never an approval. Refusals map to
`403` (unauthorized or author self-review), `409` (duplicate), `429` (rate
limit), `422` (malformed or stale head) and `502` (the post or the record
failed).

`bin/hive-review-verdict.sh` wraps the route and exits non-zero unless the
hive answers `ok:true`:

```bash
bin/hive-review-verdict.sh --repo owner/name --number 42 \
  --verdict-file verdict.json [--body-file comment.md]
```

It reads `HIVE_URL`, `HIVE_REVIEWER_TOKEN` and `HIVE_REVIEWER_TOKEN_FILE`. The
verdict file must be one object with a `head_sha`; `--head`, if given, may only
confirm that value, and a mismatch is refused. `--body-file -` reads the
comment from stdin; without it the report's `summary` is used.

## Point Clankers at CI work

The `ci-maintainer` role is an issue lane. An operator who wants contributor
Clankers to take CI work:

1. adds `ci-maintainer` to `hub.clanker_agent_roles`;
2. grants it per login in `hub.clanker_agent_grants`;
3. keeps the CI-maintainer lane supplied with actionable issues. The shipped
   agent matches titles and labels containing `workflow-failure`, `ci-failure`,
   `nightly`, `coverage`, `regression`, `ga4` and `analytics`, and an issue
   explicitly assigned to the `ci-maintainer` lane routes to it regardless of
   keywords.

The contributor's relay then runs with `HIVE_AGENT_ROLE=ci-maintainer` and
reads the lane with:

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/role-work?role=ci-maintainer"
```

Each item contains the repository, issue number, title, URL, lane and a
`claim_key`. Claiming is exclusive, so two Clankers cannot take the same item:
the second gets `409` and the holder's name. The lane offers actionable issues,
not pull requests. Pull-request repair is ordinary relay fix-pr work, which
this surface does not serve.

## Run a hive doctor

A `hive-doctor` role lets a contributor's ClankeR diagnose a hive they do not
operate, explain the findings, propose fixes, and file actionable reports under
the contributor's own identity. The role ships in v6 and is disabled until an
operator grants it.

Enable it on either path:

```yaml
hub:
  clanker_agent_roles:
    - hive-doctor
  clanker_agent_grants:
    - login: octocat
      role: hive-doctor
```

or, for an ordinary relay claim rather than a ClankeR agent role:

```yaml
hub:
  contribute_delegatable_roles:
    - hive-doctor
```

Both paths also require the matching per-contributor role grant, and the
`trusted` floor applies. A hive needs no resident `agents.hive-doctor` entry;
the config loader accepts the role without one.

The dashboard's role list is built from configured agents, and `hive-doctor`
has no resident agent entry, so the role is not in the Settings dropdown. Set
these lists in `hive.yaml` (or through the hub configuration) with the role
spelled `hive-doctor`.

The doctor has no work lane, so `GET /api/contribute/role-work` offers it
nothing. `GET /api/contribute/role-trust` evaluates configured agent names
only, so it answers `allowed:false` with an unknown-agent-role reason for
`hive-doctor`. Do not use those two routes as the doctor's preflight: admission
happens when the relay claims the role over its WebSocket connection.

The contributor's relay requests the role with `HIVE_AGENT_ROLE=hive-doctor`.
Connected doctors appear in the dashboard's **Hive Doctors** section under
their authenticated GitHub login, with the identity detail read from
`GET /api/doctors/identity`.

### What the doctor may do

The declared action set is closed: `diagnose`, `explain`, `report`,
`propose-fix`, `file-issue` and `comment-issue`. It refuses `merge`,
`push-other-branch`, `change-config`, `restart`, `upgrade`, `close-issue`,
`relabel` and `approve`, and says why in its report. No signal converts a
refusal into an allowed action.

The doctor reads only diagnostics the hive already serves: `GET /api/health`,
`/api/status`, `/api/version`, `/api/providers/headroom`, `/api/budget/history`,
`/api/contribute/fleet`, `/api/contribute/status`, `/api/v1/queue`,
`/api/canvas/ci`, and `hive-gh pr checks` for one pull request.

### File through `hive-doctor-file`

`hive-doctor-file` is the doctor's only issue-writing path. It checks the
declared action set, searches open issues for the per-hive signal marker, and
comments on a matching issue instead of opening a second one. A failed
duplicate search refuses the write. It reserves a slot in a local daily ledger
under a lock before writing, and refuses when the ledger is unreadable or
exhausted.

```bash
hive-doctor-file --repo <owner/repo> --hive-id <id> --version <v> --commit <sha> \
  --signal <signal> --summary "<one sentence>" \
  --checked "health: ok; relay-state: <what you saw>" \
  --repro "<sanitized command, log pointer or metric>" --contributor <your GitHub login>
```

Use `--dry-run` to print the report without writing. The action is
`file-issue` by default; `--action` accepts only a declared action. The
remaining flags are `--hive-slug`, `--hive-name`, `--spoke-url`,
`--project-org`, `--acmm`, `--cluster-id` and `--ledger`.

Volume is bounded:

- at most 3 writes per run, enforced in memory by one filer instance;
- at most 10 writes per UTC day per hive on this contributor's relay, enforced
  by the local ledger (default `~/.hive-doctor/ledger-<hive>.json`).

The run limit depends on the doctor's compliance across separate CLI
invocations; only the day ledger spans them. Separate contributors, machines,
hive IDs or ledger paths have independent budgets. There is no hub-wide quota.
When a cap is reached, the finding stays in the run output.

Exit codes: `0` wrote or commented, `1` the write failed, `2` the request was
refused before writing, `3` a cap refused it.

The `hive doctor` command documented in
[Troubleshooting](troubleshooting.md#report-configuration-risks-hive-doctor) is
a different feature: it checks a hive's own configuration on the hive host. It
is not this role and does not file issues.

## What you cannot do

A ClankeR running a role does not gain the resident agent's secrets, the hive's
GitHub App token, merge rights, or permission to push to anyone else's branch.
Its writes are attributed to the contributor's own GitHub identity.
