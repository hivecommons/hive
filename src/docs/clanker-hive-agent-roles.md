# Run a hive agent role in your ClankeR

A ClankeR normally takes contributor tasks as an ordinary relay. A contributor
can also run a **hive agent role** in that ClankeR: the hive then reports the
role as running in the contributor's relay, as its own row naming the role and
the person, instead of relabelling the hive's own agent of that role.

This path is separate from, and stricter than, the delegated roles described in
[Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#delegated-clanker-agent-roles).
A role in `hub.contribute_delegatable_roles` is not thereby runnable as a
Clanker agent role, and neither list inherits from the other.

For the short path to a working reviewer and scanner, and how to scale and
operate a fleet of them, see
[Deploy and scale ClankeRs as hive agents](clanker-deploy-and-scale.md).

Since [#26319](https://github.com/hivecommons/hive/issues/26319) this is the
only path a relay's own role request can take on a configured hub. A relay
that connects with `HIVE_AGENT_ROLE=<role>` is authorised exactly like a lane
worker running the same role: `hub.clanker_agent_roles` plus a
`hub.clanker_agent_grants` entry for the login, with `max_runners` capping
the fleet. A hub with no role config has no grant list to consult and keeps
the historical display-label admission instead.

**Migration note.** Before #26319, a relay asking for one of the delegated
roles (`scanner`, `quality`, `outreach`, or anything an operator had added to
`hub.contribute_delegatable_roles`) was admitted without a ClanKeR grant, and
only `reviewer` was routed to the grant gate. Such a relay is now refused at
connect with a reason naming the missing setting. Operators running role
relays on the delegated path must add each role to
`hub.clanker_agent_roles` and grant it to each login before upgrading; the
role's work and lanes do not change, and `max_runners` (not the tier limits)
becomes the fleet's bound. Relays that ask for no role are unaffected, and so
are the owner's "Acting as" assignments.

This page covers the three things a role-running ClankeR does:

- check that the hive permits the role for this identity;
- take work from the role's lane and claim it;
- record the result where the hive already records results for that role.

Two roles have their own dedicated paths: the reviewer delivers a verdict
through `POST /api/contribute/review-verdict`, and the hive doctor files
through `hive-doctor-file`.

To run several relays at once under one login, each in a different role, see
[Run two or more ClankeRs with different roles under one login](#run-two-or-more-clankers-with-different-roles-under-one-login).

## One launch contract: what differs per role

Every runnable role shares one contract
([#26319](https://github.com/hivecommons/hive/issues/26319)) on the lane
worker's side: one command starts it (`bin/clanker-run.sh --role <role>
[--count N]` on a laptop, the role-generic lane worker as a pod entry
point), one lane lists its work (`GET /api/contribute/role-work?role=<role>`),
one claim protocol holds it (`role-work` claim, renew, release), one presence
call reports it (`POST /api/contribute/worker-presence`), one scaling signal
sizes it (the lane's `offerable_total`), and one authorisation model admits
it (`hub.clanker_agent_roles` plus a `hub.clanker_agent_grants` entry with
`max_runners`). Two kinds of work run outside that claim endpoint: an issue
role the launcher starts as a websocket relay — because the lane worker cannot
confine its turn there or the role has no policy of its own (the paragraph
below the table) — which the selector hands work to from the same lane, one
holder per item across both paths ([One issue, one
worker](#one-issue-one-worker)), and a turn run by a scheduler through
`bin/producer-entrypoint.sh` instead of the lane worker. The table below is the whole difference
between the roles: the lane each one reads, the turn adapter one claimed
item runs, and the role-specific extras. Nothing else differs.

| Role | Lane | Turn adapter | Role-specific extras |
| --- | --- | --- | --- |
| `reviewer` | `review_queue` (the ranked PR queue) | **review** — one review turn; the verdict is delivered through `POST /api/contribute/review-verdict`, never pushed | per-repository verdict grant (`review.external_verdicts.grants`) and its own rate limit; the entry point is the reviewer farm's own worker loop |
| `adjudicator` | `adjudication_queue` (escalated hive PRs) | **adjudicate** — one of four verdicts, delivered with the claim release | never lifts a person's hold without the separate setting that says it may |
| `ci-maintainer` | `ci_queue` (open PRs with failing checks) | **CI fix** — pushed to that pull request's own head branch with the worker's own login; never a second PR, never a force-push | — |
| `scanner` | `issue_lane` (the board's actionable band, the fixing rows, rework and stale-claim takeovers) | **scanner turn** — one item, one pull request with the login's own credentials | — |
| `quality`, `architect`, `outreach`, `guide`, `operations`, `telemetry`, `sec-check`, `experimenter` | `issue_lane` (actionable issues in the role's own lane) | **scanner turn** — the same one-item turn against the role's own policy: `HIVE_SCANNER_POLICY` when set, else `<role>.md`, else `<role>-full.md` from `HIVE_SCANNER_POLICY_DIR` (default `src/policies`; the contributor image ships them under `/usr/local/share/hive/policies`). A role with neither file takes no `issue_lane` row by default rather than run the scanner's policy | — |
| `strategist`, `redteam` | `cadence` (one "turn due" item while the governor's cadence allows it) | **produce** — one bounded turn filing issues from the role's prompt template | — |
| `dedupe` | `cadence` (its repository-wide consolidation turn) | **produce** — the same bounded turn, from its own prompt template | its class is `resolves`, so Drain mode never holds it; its lane follows its own governor cadence without the class being listed |
| `brainstorm` | none (advisory, cadence-kicked) | — | no Clanker work stream |
| `supervisor` | none | — | never runnable by a Clanker (`hub.clanker_agent_roles_never_runnable`) |
| `hive-doctor` | none (a diagnostic wrapper) | — | files through its own bounded filer, `hive-doctor-file` |

A relay that asks for a role is authorised by the same grant gate
(#26319) and is handed work from the same lanes by the websocket selector;
for the ci, adjudication and cadence lanes it is refused outright
(`agent_role_no_work_lane`) and the lane worker is the only entry point.
Locally the launcher starts every issue role (`issue_lane`: the scanner,
quality, guide, ...) on the lane worker too, but only when the worker's own
`scanner-worker.sh serves-issues` answers yes for that role: its turn is
confined (Claude Code's native OS sandbox, the contributor container or the
broker), `issue_lane` is among its sources, and the role has a policy of its
own (the table above). The backend must be `claude` and a worker token
readable. Otherwise the role starts as a relay, whose local mode confines the
turn. `HIVE_CLANKER_ISSUE_ROLES=relay` keeps every issue role on the relay; a
running instance moves only when it is stopped and started again. A
`HIVE_SCANNER_POLICY` set in the worker's environment file applies to every
role the launcher starts on the worker, so leave it unset there and let the
role pick its own. The k8s template points each pod at the image's policy
directory the same way. An operator
may still run a mixed fleet — relays and lane workers share one queue, and
the hub's one-issue and one-fixer rules keep the two consumers
off the same item.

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
- The grant, not the contributor's trust tier, sizes a ClankeR fleet.
  `hub.tier_limits` (`max_concurrent`, `max_per_hour`, `max_per_day`) meter a
  contributor's ordinary relay sessions; a ClankeR-run agent holding its role
  is never refused work with `concurrency_limit`, `hourly_limit` or
  `daily_limit`, and its tasks do not use up the allowance of the same
  account's ordinary relays. Each runner holds one task, so `max_runners` is
  the bound: set it on the grant when you want one.

### Which roles can be ticked

The roles an operator may permit are not a fixed list. They are read from the
agents this hive has configured at the moment the settings are opened
(`hub.clanker_agent_roles_available` on `GET /api/config/governor`):

- Every configured, enabled agent is offered under its own **name**, which is
  what a ClankeR puts in its role claim, and under its `role` when it sets one.
  An agent named after its function, such as `adjudicator` (whose `role` is
  `reviewer`), is therefore offered as `adjudicator`.
- Adding an agent makes it available on the next read, with no restart. It is
  **not** permitted and **not** granted: an operator still ticks the role and
  grants it to each contributor, for every agent including new ones. Until the
  role is ticked in Settings, its checkbox on a contributor's card is locked;
  the tooltip says where to turn it on, and the hint links to the setting.
- Removing an agent takes it off the list. Its entry in
  `hub.clanker_agent_roles` and its grants are kept, not silently deleted, and
  are reported as orphans in `hub.clanker_agent_orphans` (`roles` and
  `grants`). An orphan admits nobody: the gate refuses with
  `agent role "<role>" is not configured on this hive`. Settings shows an
  orphaned role ticked with the note "agent no longer configured"; untick it to
  remove it and its grants. A hive whose config still holds an orphan loads
  normally, and a save that carries a stored orphan is accepted; only adding a
  role, or a new grant, for an agent that does not exist is refused.
- The one deliberate exclusion is a named rule,
  `hub.clanker_agent_roles_never_runnable` (role to reason): `supervisor`,
  because it manages the fleet. No setting makes a role on that rule runnable.
- `hive-doctor` is an external diagnostic role with no resident agent. It can
  be permitted and granted without an agent of that name and is never an orphan.

`hub.clanker_agent_role_lanes` says, for every role on the list, what a ClankeR
holding it can be handed: `review_queue`, `ci_queue`, `adjudication_queue`,
`issue_lane`, `cadence`, or `none` with the reason (for example a
cadence-kicked role with no separable work). A
role with no lane is still listable and grantable. An agent the built-in lane
table does not name (any agent you add) defaults to `issue_lane`: issues
labelled with its lane name, or matching its `lane_keywords` and
`detect_keywords` when it sets any. That default is used because a label is the
one routing signal every user-added agent already has. An agent that sets
`role` takes the lane of that role, with one exception: the agent named
`adjudicator`, and any agent whose `role` is `reviewer` and whose
`queue_effect` is `resolves`, reads `adjudication_queue` (the escalated pull
requests, see [Run an adjudicator](#run-an-adjudicator)), not the review queue.
A `reviewer`-role agent with the default `gates` effect keeps the review queue.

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
form admits. An operator write also refuses `supervisor` and adding any role
that is not a configured agent role, except `hive-doctor`, which has no
resident agent entry by design. A role already stored whose agent was removed
is an orphan and is carried, as described above.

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

## Run two or more ClankeRs with different roles under one login

One GitHub login can run several relays at the same time, each doing a
different job: for example one that works issues as a `scanner` and one that
reviews pull requests as a `reviewer`. Each relay asks the hive for its own
role with the `HIVE_AGENT_ROLE` environment variable.

Two things used to get in the way and no longer do
([#26278](https://github.com/hivecommons/hive/issues/26278),
[#26279](https://github.com/hivecommons/hive/issues/26279)): a relay that
asked for `reviewer` was refused even when its login held the grant, and a
role the owner set on the contributor applied to every relay of that login,
so both relays ended up with the same role. Since
[#26319](https://github.com/hivecommons/hive/issues/26319) the same rule
covers every role, not just `reviewer`: a relay that asks for a role with
`HIVE_AGENT_ROLE` always runs it on the ClanKeR path of this page on a
configured hub, never on contributor delegation.

Words used below: the **owner** is the person who administers the hive. The
**contributor** is the person who runs the relays. A **relay** is the program
on the contributor's machine that connects to the hive and runs the AI tool.

### What the owner does, once

**1. Allow each role for the contributor.** The rule is the same for every
role the relay asks for, because
[#26319](https://github.com/hivecommons/hive/issues/26319) unified the two
formerly different checks into one:

| Role the relay asks for | What must be true on the hive |
| --- | --- |
| any role | The role is listed in `hub.clanker_agent_roles`, and the contributor's login has an entry for that same role in `hub.clanker_agent_grants` ([Enable the role](#enable-the-role-default-deny)). The contributor's trust tier must meet the role's floor (see the table there). |

In every case the agent of that name must exist on the hive and be enabled,
and `supervisor` can never be asked for. `hub.contribute_delegatable_roles`
no longer admits a relay's own role request; that list still governs the
owner's "Acting as" assignments of delegated roles (see
[Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#delegated-clanker-agent-roles)).

The `reviewer` grant can be written in three ways, all with the same result:

- in **Settings**, in the contributor relay section, tick `reviewer` and add
  the grant for the login;
- in **All agents**, with the **Authorize** action on that contributor's
  not-authorized row;
- over the API, as the owner:

  ```
  POST /api/contribute/clanker-grant
  {"login": "<login>", "role": "reviewer", "action": "authorize"}
  ```

**2. Set "Acting as" to "relay decides".** On the contributor's card on the
contribute page, the **Acting as** control has three kinds of choice:

| Choice under **All relays of `<login>`** | What every relay of that login gets |
| --- | --- |
| **relay decides** | The role that relay asked for with `HIVE_AGENT_ROLE`. This is the one to pick. |
| **none (general work)** | General work, whatever the relay asked for. |
| a role name | That role, whatever the relay asked for. |

The same choices under **This relay only** change just the relay on that card.
To give two relays different roles without `HIVE_AGENT_ROLE`, pick a role under
**This relay only** on each card.

A role name or **none** for all relays overrides `HIVE_AGENT_ROLE` on all of the
contributor's relays without refusing any of them, which is how two relays end
up with the same role. The API form of **relay decides** is
`PUT /api/contributors/{id}/agent-role` with `{"agent_role": "unassigned"}`.
The change applies to each relay the next time it connects.

**3. Leave room for the number of relays.**

- Any role's grant may carry `max_runners`. It is the most relays of that
  role that login may have connected at once; `0` or no value means no limit.
- A relay running a role it asked for is a ClanKeR runner for every role
  since [#26319](https://github.com/hivecommons/hive/issues/26319), so no
  role relay is metered by the login's trust-tier limits in
  `hub.tier_limits` (`max_concurrent`, `max_per_hour`, `max_per_day`): size
  the fleet with `max_runners` on the grant. Only the login's ordinary
  relays, without a role, share the tier limits.

### What the contributor does

Each relay needs two things of its own: a role, and a name the hive can tell
apart from the contributor's other relays. Pick one of the four ways below.
They all end the same way: one relay process per role.

A role is read when the relay starts. To change a relay's role, stop it and
start it again with the new value.

#### With hivectl

`hivectl` keeps each named relay in its own directory,
`~/.config/hive/instances/<name>`, and uses the name as the relay's session on
the hive, so two named relays never share state. This example assumes the hive
is already saved as `acme` (`hivectl hives list` shows your saved hives):

```bash
# save two relays for the hive "acme"; the names are yours to choose
hivectl hives add acme --relay acme-scan   --backend claude --model <model>
hivectl hives add acme --relay acme-review --backend claude --model <model>

# start each one with its own role
HIVE_AGENT_ROLE=scanner  hivectl relay start acme-scan
HIVE_AGENT_ROLE=reviewer hivectl relay start acme-review

# look at one, or stop one
hivectl relay status acme-review
hivectl relay stop acme-review
```

`hivectl relay start` passes `HIVE_AGENT_ROLE` from the shell it was run in to
the relay. A `HIVE_AGENT_ROLE` line in that relay's own
`~/.config/hive/instances/<name>/contributor.env` wins over the shell. Starting
a relay that is already running changes nothing, so a new role needs
`hivectl relay stop <name>` first.

#### With just, from a hive checkout

The same two named relays can be started from a checkout:

```bash
HIVE_AGENT_ROLE=scanner  just contribute-hive-instance acme-scan
HIVE_AGENT_ROLE=reviewer just contribute-hive-instance acme-review
just contribute-stop acme-review
```

Without named relays, give each relay a different `HIVE_SESSION` label
instead, one terminal each. Two relays of the same backend with the same
label, or with no label, count as one session and hold only one task between
them:

```bash
HIVE_SESSION=scan   HIVE_AGENT_ROLE=scanner  just contribute-hive claude   # terminal 1
HIVE_SESSION=review HIVE_AGENT_ROLE=reviewer just contribute-hive claude   # terminal 2
```

`bin/clanker-run.sh --role scanner --count 2` starts several local relays of
one role and names each one `<role>-<n>` for you. For `--role reviewer` it
starts [reviewer farm](#run-a-reviewer-farm) workers instead of relays, and
for a role whose lane the relay is refused (`ci-maintainer`, `adjudicator`)
it starts the [lane worker](#point-clankers-at-ci-work): the launcher asks
the hive for the role's lane and picks the entry point, so the same command
runs every role.

#### In Kubernetes

`just contribute-k8s <namespace> <file>` writes a Namespace, a ConfigMap, a
Secret and a Deployment with one relay. The object names are fixed, so use one
namespace per relay. The generated ConfigMap does not carry a role or a
session label; add both to its `data` before applying. The pod reads every key
of the ConfigMap as an environment variable:

```bash
just contribute-k8s clanker-scan   scan.yaml
just contribute-k8s clanker-review review.yaml
```

```yaml
# in scan.yaml, under the ConfigMap's data:
  HIVE_AGENT_ROLE: "scanner"
  HIVE_SESSION: "scan"
# in review.yaml, under the ConfigMap's data:
  HIVE_AGENT_ROLE: "reviewer"
  HIVE_SESSION: "review"
```

```bash
kubectl apply -f scan.yaml
kubectl apply -f review.yaml
kubectl -n clanker-review rollout status deploy/hive-contributor
```

Each file holds the contributor's registration token and GitHub token in its
Secret. Treat the files as secrets. See
[Kubernetes contributor workload](contributor-relay.md#kubernetes-contributor-workload).

#### With Forager

[Forager](https://github.com/hivecommons/forager) is a Linux desktop app that
runs relays for you. It has no releases yet. What follows applies to its test
builds, which [Testing Forager](https://github.com/hivecommons/forager/blob/main/docs/testing.md)
shows how to install, and to builds from source.

- **The first relay.** On the **Choose a hive** screen, under **Before you
  start**, type the role into the **Agent role** box (leave it empty for
  general work) and press **Start**. Forager remembers the role for that hive
  and passes it to `hivectl` as `HIVE_AGENT_ROLE` each time it starts the
  relay. A role you change while the relay runs is used at its next start.
- **The second and later relays.** On the same screen, choose **Run more than
  one relay**. On the **Your relays** screen, add a relay with its own name,
  role, model and effort, then press **Start** on its row. To change
  its role, remove the relay and add it again. The screen also lists named
  relays of that hive that you started with `hivectl` as shown above.

Forager's own guide has the details:
[Run two or more ClankeRs with different roles](https://github.com/hivecommons/forager/blob/main/docs/using-forager.md#run-two-or-more-clankers-with-different-roles).

### Check that each relay got its role

- **On the hive.** The contribute page lists each connected relay on its own
  row. While a relay works a task, its status ends in `as <role>`. The owner
  also sees the **Acting as** control on the row, which should read
  **relay decides**. A role relay (reviewer, scanner, quality and the rest) admitted
  through its grant also appears in **All agents** as its own row, naming the role and the person.
- **In the relay's output.** A relay that was admitted prints
  `Authenticated with <hub> as <contributor id> (tier: <tier>)`. A relay whose
  role was refused prints `Authentication with <hub> failed: <reason>` and
  exits. The output is in the terminal for `just`, in
  `~/.config/hive/instances/<name>/relay-launch.log` for `hivectl relay start`
  (which also prints the end of that log when the start fails), and in
  `kubectl -n <namespace> logs deploy/hive-contributor` in Kubernetes.

The relay's own output does not name the role it was given, and
`hivectl relay status` does not report it. The hive's pages are where to
look.

### Refusals and what to do about them

The `<reason>` after `Authentication with <hub> failed:` is one of these.

| Reason | What it means | Fix |
| --- | --- | --- |
| `agent role "<role>" is not permitted to be run by a Clanker; add it to hub.clanker_agent_roles` | The role is not in `hub.clanker_agent_roles`. Since [#26319](https://github.com/hivecommons/hive/issues/26319) this, not `hub.contribute_delegatable_roles`, is what a relay's own role request is checked against, for every role. | The owner ticks the role in **Settings** ([Enable the role](#enable-the-role-default-deny)) and grants it to the login. |
| `contributor "<login>" has no grant to run agent role "<role>" in a Clanker; add one to hub.clanker_agent_grants` | The role is permitted but this login holds no grant for it. | The owner adds the grant for the login ([Enable the role](#enable-the-role-default-deny)). |
| `trust tier "<tier>" cannot claim agent role "<role>"` | The contributor's trust tier is below the role's minimum. | The owner raises the contributor's tier. |
| `agent role "<role>" is not enabled for contributor delegation` | The role was assigned by the owner ("Acting as") but has since been removed from `hub.contribute_delegatable_roles`, and the relay reconnected. | The owner restores the role in `hub.contribute_delegatable_roles` or clears the assignment. |
| `agent role "<role>" requires an operator grant` | The role was assigned by the owner ("Acting as") as a delegated privileged role (`ci-maintainer`, `sec-check`, `architect` or `hive-doctor`) and the contributor has no grant for it. | The owner adds the role grant on the contributor's card. |
| `unknown agent role "<role>"` | No agent of that name or role exists on the hive. Often a typing mistake. | Check the spelling against the roles the owner can tick. |
| `agent role "<role>" is disabled` | The hive's agent of that role is switched off. | The owner enables the agent, or the contributor picks another role. |
| `supervisor is not delegatable` | `supervisor` manages the hive's own agents and is never given to a relay. | Pick another role. |
| `contributor "<login>" is already running <n> Clanker runner(s) of agent role "<role>", at or over the max_runners limit of <limit> ...` | The grant's `max_runners` is used up. Seen when two reviewer relays connect at the same moment, or, after `Clanker grant revoked:`, when the hive re-checks a running relay and the owner has lowered the limit. | Stop a relay of that role, or the owner raises `max_runners`. |

Three things that look like a refusal and are not:

- **Both relays show the same role.** The owner's **Acting as** is set to a
  role or to **none**. Set it to **relay decides** (step 2) and restart the
  relays.
- **A relay is connected and never gets a task.** There is no work in that
  role's lane (a role relay is not held back by the login's `max_concurrent`
  tier limit since [#26319](https://github.com/hivecommons/hive/issues/26319);
  only the login's ordinary, role-less relays are).
- **A relay still has its old role.** It was already running when the role was
  changed. Stop it and start it again.

More on the relay itself, including every environment variable it reads, is in
[Contributor relay](contributor-relay.md#acting-as-a-spoke-agent-role).

## Work lanes: what a role may take

While [Drain mode](agent-configuration.md#drain-mode-producer-hold) is on, the
lane of a role whose queue effect is `produces` (and which is not on the Drain
exempt list) offers nothing: the listing
answers `200` with no `items`, `offerable_total: 0`, `refusal:
"producer_drain"`, a `reason` naming the deadline and a `drain` block, and a
new claim is refused with status `drained` (`409`). Renew and release are
unaffected, so a worker finishes what it holds. Lanes of roles that resolve or
gate work are not touched.

`GET /api/contribute/role-work?role=<role>&limit=<n>` returns the items the
role's lane currently offers, each with its claim state.

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/role-work?role=reviewer&limit=10"
```

The response carries `generated_at`, `role`, `lane`, `source`, `reason`,
`limit`, `total`, `claim_ttl_s`, and `items`. `claim_ttl_s` is how many
seconds a claim taken from this lane lasts without renewal; renew at a third
of it rather than at a compiled-in interval. A claim whose holder stops renewing
can also end before its TTL (hivecommons/hive#25724): once its last renewal is
older than the presence window and the holder has no live presence, the lane
listing and the cleanup tick release it with reason `holder_not_live`.
Renewing is itself proof of life, so a holder that keeps renewing is never
released this way, and with the default TTL (shorter than the presence window)
the TTL alone ends a dead holder's claim. Presence is per worker: a
`login#instance` holder is live through that instance's own worker-presence
row, or a row of the same login and role naming the item as being worked - a
sibling pod's heartbeat or the login's relay does not count - while a bare
login is live through a relay heartbeat or any row of the login for the role.
A hive that has just restarted judges no holder absent until the process has
been up for the longer of `hub.clanker_lane_holder_boot_grace_s` seconds
(default 300) and a whole presence window (15 minutes at the defaults):
presence is in memory and empty after a restart, while claims are read back
from the ledger, and a holder that heartbeats at its normal cadence must have
had time to be seen here.
An item whose holders keep vanishing is backed off: the first
`holder_not_live` release re-offers it at once, and from the second
consecutive one a claim of it answers `backing_off` until `not_before` (1
minute, doubling to a 15 minute cap; a holder's own release clears the count).
Each item has
`source`, `role`, `repo`, `number`, `title`, `url`, `lane`, `claim_key`, and,
while another worker holds a live claim, `claimed_by`, `claimed_since` (when
the holder took it, RFC 3339) and `claim_expires_at`.

An issue lane page (the scanner's and every other issue role's) is cut from a
shared snapshot of the role's lane, not built for each caller. The hive
builds a role's lane at most once every 5 seconds, and every worker that
lists it meanwhile is served that one build, so a pool polling together costs
one pass over the board instead of one per worker
([#26060](https://github.com/hivecommons/hive/issues/26060)). `lane_snapshot_at`
says when that build started: `items`, `withheld`, `offerable_total` and
`lane_total` are as old as it. Normally that is under 5 seconds. While a
rebuild is running the previous snapshot is still served, up to 30 seconds
old; past that a listing waits for the rebuild, and a listing that has no
snapshot to be served (the caller gave up first, or the build failed) answers
`503` with `Retry-After` rather than an empty lane. Three things are never
taken from the snapshot:

- `claimed_by` / `claim_expires_at` are read from the claim ledger for every
  response, so a holder shows on the next listing and a release frees the row
  on the next listing.
- `capacity`, the page `limit` and the grant check are the caller's own.
- close-terminal work is moved between `items` and `withheld` for this
  caller after the shared snapshot is read. The issue's effective repository
  permission is server-verified and a caller without close authority receives
  a `close_permission` withheld row.
- A claim is decided against the hive's current state for that one item, not
  against the listing: an item that left the lane after `lane_snapshot_at` is
  refused `not_in_lane` even though a page still showed it. A release that
  pushed a head, or that reported nothing to push, also drops the snapshot, so
  the releasing worker's next listing does not offer the item back.

`items` is what the dispatcher would hand a connection with no narrower
gates of its own, not the raw lane: the same withholding predicates the
websocket selector applies — a claim on
the issue held by another worker (the issue-claim ledger or a live relay
task; distinct from a LANE claim, see below), an issue covered by an open
pull request, a tracker or owner-only issue, a cooldown, an issue the
operator parked with a queue hold (`operator_hold`), a repository the
contributor rules refuse — move an item out of `items` and into `withheld`,
each row carrying `repo`, `number`, `reason` (the ladder's code, e.g.
`open_pr_claim`, `tracker`, `in_flight`, `human_claim` for an issue a
person has claimed), `filtered` (the
`task_unavailable.filtered` key a relay already prints for the same
refusal, e.g. `claimed_by_pr`, `excluded`), `short` ("covered by #152",
"tracker", "claimed by @Karibhou") and `detail`, together with the evidence
for the refusal it names: `title` and `url` always, and, depending on the
reason, `claim_url` and `claim_author` (an open pull request),
`claimed_by` (an issue claim or a task in flight) or `cooldown_until`
(when a cooldown lapses). A close-only item also carries
`reason: close_permission` and is absent from `items` for a caller whose
verified repository permission cannot close issues, even though the shared
anonymous lane snapshot contains it. The dispatcher still keeps
a few connection-level gates the lane does not count — the connection's
repo scope and push holds, and the hold an active stacking plan
(`governor.stacked_prs`) puts on a candidate — so on a stacking-configured
hive a stack-held item can still appear in `items`; the lane counts what
every connection is refused, not what one connection is spared. A claim
taken through the
lane's OWN claim endpoint is the other kind of "live claim": that item stays
in `items`, marked `claimed_by`/`claim_expires_at`, because the lane
registry is what a worker renews or releases.
`offerable_total` is how many items are actually on offer to this caller
after caller-specific gates, including close permission. `lane_total` is the
whole shared lane after all items and refusals are counted, so it remains
stable across callers; the `withheld` array itself is one page, capped at
200 rows, and `total` equals `lane_total`.
Scale replicas on `offerable_total`, never on `total` — a lane can be large
while nothing in it is offerable. On the issue lane `actionable_total` is the
board's own count (every row of every `repo.ActionableIssues` list): every one
of those rows appears in `items` or `withheld`, so the lane can say "10
actionable, 0 offerable" honestly instead of omitting rows it refuses.
Fix-queue pull requests and author-owned rework pull requests, which the lane
also offers in `items`, are not board rows: `offerable_total` and `lane_total`
count them, `actionable_total` does not. The
reserved reasons `blocked`, `needs_human` and `meta_tracker` name the standing
labels that make an actionable issue a person's work, `partially_addressed` a
partly done issue a person has to answer for, `role_mismatch` names an issue outside the role's band, and
`settled_after_push` names an item CI/review own until its head moves or the
settle window lapses. Accounting reasons (`closed_row`, `unreadable_row`,
`duplicate_row`, `unclassified`) keep a board row that is not workable in the
totals rather than letting it disappear.
With `decisions.worker_verdict: evaluate`, the lane withholds an issue as
`worker_verdict` when the workflow verdict gives it to nobody or to another
worker, and a fix-queue pull request the same way when the verdict gives it
to neither the hive's fixer (for the hive's own pull request) nor its
contributor ([The fix queue](one-decision-rule.md#the-fix-queue)). The row carries `filtered: excluded` and displays the tag `Not a contributor's`.

`limit` defaults to 50 and is capped at 200. A caller with no credential, or
one GitHub rejected, gets `401`; a role the caller may not run gets `403`. A
token GitHub cannot confirm right now is not a `401`: see
[When a worker route fails](#when-a-worker-route-fails).

An issue lane is the whole **unclaimed set**, not only issues, and it is not
scanner-only: every issue role (scanner, quality, architect, outreach, guide,
operations, telemetry, sec-check, experimenter) reads the same sources. It
offers, in ONE order:

- actionable issues (`source: issue_lane`);
- the board's own stage-070 rows that need remediation and are NOT the
  hive's own pull requests (those are the rework path's rows,
  `contribute.hive_authored_rework`, hivecommons/hive#26253) — a reviewer
  `changes_requested` on the current head (`source: fix_review`), a branch
  conflicting with its base or wearing `needs-rebase` (`source: fix_conflict`),
  or a red check (`source: fix_ci`) — each carrying `head_sha`,
  `failing_reason`, `review_summary`, `failing_checks`, `conflicting`,
  `from_fork` and `branch_writable`. When the tracker has no CI or review
  verdict on the head yet, the row's parked reason names the red instead:
  `check-failure`, `check-failing:<name>`, `required-check-failing:<name>`,
  `optional-check-failing:<name>`, `status-*` and `ci-red` are a red check;
  `conflicting`, `not-mergeable`, `label:needs-rebase` and any reason that
  says "conflict" are a conflict; `reviewer-verdict:changes_requested` is a
  review ask. A 070 row the lane cannot hand a fixer (a shared-CI incident,
  external CI, a red base, a fork without maintainer edits, a human author —
  engaged or not, until an operator adopts the PR, `fixing_human_author` — a
  foreign bot, an operator hold, or one somebody holds right now)
  is reported in `withheld` with its `fixing_*` reason, never silently
  dropped. A clanker author counts as non-human here only when the PR
  author's login is a contributor registered on this hive: the tracker also
  reads clanker from the `-- hive:` attribution trailer in a PR body, which
  anyone can paste, so a row whose clanker kind no registered identity backs
  is withheld as `fixing_human_author`. The one exception to "never silently
  dropped" is a row whose current head a lane worker just pushed and released:
  it is in neither list while CI and the re-review settle that head, as on
  every other lane. The `fixing_*` codes are part of the same registered withheld
  vocabulary as the issue ladder's and the reviewer lane's codes.
  "Holds right now" (`fixing_already_taken`) means a live holder, in the
  board's own reading: a hive fix kick that is running, a worker the live
  roster reports on the PR, the hive's rebase loop while it still has the
  head, or a head pushed after the red signal that CI and the re-review have
  not answered yet. A record that somebody once picked the PR up (a claim
  ledger row, a claim comment, a kick history entry) with no live holder
  behind it does not withhold the row: the board captions it
  "Needs remediation · unclaimed" and the lane offers it.
  A claim on a fixing row is exclusive per pull request across every issue
  role and the CI queue lane (a 070 PR with a failing check is a candidate on
  both — the CI queue selects by red state, not by stage — so a CI-lane claim
  on a fixing row takes the same exclusive claim): once one lane's worker
  holds it, a claim in any other role answers
  `held` naming that holder, the row reads `claimed_by` that holder on every
  role's lane (the CI queue's page included), and a head one role pushed and
  released settles for all of them. Issue claims stay keyed by role;
- author-owned PRs returned to a contributor at `stage/072-returned-to-contributor`
  (`source: rework_author_owned`). A rework item is only this hive's
  **owner's** work: it is offered when that owner has no live relay here (a
  known absence, never a missing presence source) or is a clanker identity,
  withheld as `owner_working` while the owner's own live clanker has it, and
  withheld as `in_flight` while a head the owner just pushed is still in CI or
  re-review, while its lane already holds the rework, or under a hold.
  A pushed head the hive has already evaluated and returned to the owner on
  that same head (`rework.reasked` on the tracker row), or one the row says
  the owner owes the next move on (`rework.owed_by: author`), no longer
  counts as in flight: the rework is owed again and the item is offered.
  A head the hive's own rebase loop still has in hand stays withheld; a loop
  that gave up, or an attempt no worker has been handed yet, does not
  withhold it.
  A rework head is offered a bounded number of times
  ([#25999](https://github.com/hivecommons/hive/issues/25999)). A claim on a
  pull request records the head it was taken at, and a turn released without
  a new head (`outcome` `completed` or `failed`, or `reason: no_head`) counts
  against that head. After `hub.clanker_lane_no_progress_cap` such turns
  (default 2) the head is withheld as `no_progress` and a claim of it answers
  `not_in_lane`, so worker after worker cannot take the same head, push
  nothing and comment on the pull request again. A release with `reason:
  not_writable` (the worker may not push to the branch) withholds the head at
  once. A new head, or a release that reports a pushed head, starts from
  zero; an `abandoned` turn is never counted; the count is kept in the
  durable claim ledger, so a restart does not re-offer the head, and a record
  lapses after seven days. The tracker row says so too:
  `adoption.pool_offered` turns false and `adoption.lane_no_progress` (also
  appended to `adoption.text`) names the turns spent and that a person
  decides. The simple workflow's lane counts turns per head instead
  ([When a worker cannot act](simple-workflow.md#when-a-worker-cannot-act)), so
  there the line can stand while other workers are still offered the head.
  External contributors' PRs are never offered here: they stay on the nudge
  path's comment-only route and behind an explicit operator Adopt, and the
  lane reports them withheld (`fixing_human_author`) rather than handing a
  worker the PR;
- for the scanner only, claimed-stage issues (`stage/020-claimed`,
  `stage/030-pr-in-progress`) whose claim is no longer live
  (`source: stale_claim`), taken back through the claim registry's own TTL and
  the same admission ladder the issue lane uses, so an umbrella, an owner-only
  issue, a tracker, an operator's `#queue-hold` park, a remembered live-gate
  refusal, an in-flight hold, a merged or open covering pull request, issue
  churn, a dependency block, a workflow label, an owner-grace window or a
  contribute filter is reported withheld rather than offered; the claim also
  runs both live forge reads an issue-lane claim makes, the cover read and then
  the unfinished-draft read.

The same fix-queue sources (`fix_ci`, `fix_review`) still reach the lane
through the nudge/reroute path; a PR that is both a board row and a queued fix
is offered once.

End-user-opened issues and the highest-priority issues lead, then the oldest
item, using the same ranking `RankActionableIssues` uses (`priority_tier`,
`priority_rank`, `age_minutes` are on each item); a board-derived row also
carries `priority_label`, which reads the same effective priority-label set the
tier does (it honours `governor.labels.priority`), and a PR's own creation age.
A relay-authored row never leads an external contributor's row of the same age.
Priority items are then moved to the front of that order:
see [Priority items](#priority-items-what-is-handed-out-first). An issue the owner gave a standing direction on carries the text
as `owner_direction`: follow it. An issue merged pull requests already did part
of carries the job as `remainder_ask`, and its `title` starts with it. Such an issue is offered even when it is a
tracker, when a merged pull request or a `no_work_needed` verdict older than
the direction would otherwise withhold it, or when it churned through
several pull requests before the direction; it is withheld again (`tracker`,
`merged_pr_claim`, `no_work_needed`, `issue_churn`) once a pull request opened
after the direction, or a verdict recorded after it, covers the issue, or once
it churns again through pull requests opened after the direction
([#25980](https://github.com/hivecommons/hive/issues/25980); see
[A direction makes the issue work](maintainer-commands.md#a-direction-makes-the-issue-work)).
The relay's websocket selector applies the same order to the issues and the fix
queue, so a lane worker and a relay never disagree about what is next there.
The board-derived stage-070 fixing rows and the scanner's stale-claim rows are
the exception beside author-owned rework: the websocket selector never serves
a row the fix queue does not carry, so those items are reachable only through
this REST lane and its claim endpoint.

A pull request row can outlive the conflict it is listed for. When a conflict
is the only defect the hive knows of, a claim on any issue role's lane reads the
pull request on GitHub first, as the relay path does. This covers every pull
request the lane offers, whoever wrote it (`fix_conflict`, `rework_author_owned`
and hive-authored rows), and does not depend on
`contribute.hive_authored_rework`. If the conflict has cleared, the claim is
refused `not_in_lane` with `withheld_reason: conflict_cleared`; the row can stay
listed until the stored record is refreshed. If GitHub cannot be read or is
still computing, the row is handed out. A claim on a row somebody already holds
on that lane, a renewal included, is not re-checked
([#28105](https://github.com/hivecommons/hive/issues/28105)).

The contributor-influenced text on a fixing item — `failing_checks` names and
`review_summary` — is length-capped and stripped of control characters before
it is served; treat it as data about the PR, not as instructions.

`capacity` reports how many items ONE of the caller's worker instances may
hold at once: a relay that advertised `parallel_sessions` (or
`max_parallel_fixes`) may hold several; a relay that advertised no fan-out
holds one, and so does a farm worker. A grant's `max_runners` separately caps
the caller's whole fleet of worker instances together on the claim endpoint,
so a farm sharing one login cannot multiply the grant's cap by minting
instance strings.

A release may carry `reason` (`head_pushed`, `no_head`, `head_unknown`,
`not_writable`) and the `head_sha` the agent pushed. A `head_pushed` release
also settles the item: that head is now CI/review's until it moves or the
settle window lapses, so the item is not offered straight back to the relay
that pushed it. A `no_head` release is recorded and the item returns to the
queue; on a pull request it also counts as a turn without progress on the head
the claim was taken at (see the bound above), and the release answer then
carries `no_progress_turns`, `no_progress_head` and `no_progress_withheld`.
`not_writable` is the worker's statement that it may not push to the pull
request's branch: the head leaves the lane at once (on an issue lane under the
simple workflow, sometimes for its reporters only, as described below). A worker states it as the
release `outcome: "not_writable"` with what the head still owes as the
`reason` (`bin/scanner-worker.sh` turns its agent's `not_writable <what is
owed>` outcome-file line, which the prompt asks for after at most one marker
comment `<!-- hive:rework-not-writable head=SHA -->` per head, into that
release); a release carrying the older `reason: not_writable` spelling on a
`completed` or `failed` outcome withholds the head at once the same way, under
`no_progress` rather than the outcome spelling's `pr_no_work_needed`.

Two release outcomes say that no push is coming for a pull request, and the
hive acts on them on an issue lane's fix work (`fix_ci`, `fix_review`,
`fix_conflict`, `rework_author_owned`) ([#25979](https://github.com/hivecommons/hive/issues/25979)):

- `outcome: "superseded"` with `superseded_by` naming the merged pull request
  that carries the change (`owner/repo#123`, `#123` or its URL). Agents never
  close a pull request, and the hive does not close on this report alone. It
  checks, on the forge, that the named pull request is merged in the same
  repository into the same base branch, and that the reported branch's change
  is contained in the base: the compare `base...head` lists no files, or every
  file it lists is byte-identical on the base tip (the already-landed closer's
  test, at most 25 files). When both hold and the hive opened the pull request,
  it is closed as `hive/superseded` with a comment naming the superseding pull
  request, through the same closer, write-back gate and autonomy level
  (`governor.auto_close_superseded`, ACMM L6) as every other supersession
  close. Otherwise the hive asks the owner once (one
  `<!-- hive:fixer-superseded-claim -->` comment that says why it did not
  close and gives the one-comment close, then `needs-human` and the stage/085
  park), including when a person authored the pull request. A pull request that
  carries a hold, `hive/keep-open` or a person's `needs-human`, or is a draft,
  is left as it is.
- `outcome: "no_work_needed"` with a one-line `reason`: the pull request needs
  no change at its current head. One such report is not kept: see
  [the conflict that cleared](#a-conflict-that-cleared-during-the-turn) below.
- `outcome: "not_writable"` with a one-line `reason`: the pull request still
  needs a push, and this worker may not push to its branch. It is withheld until
  its head moves, as `pr_no_work_needed`. Under the simple workflow, while the
  author's own relay is connected, the report binds its
  reporter only: that login is not offered or granted the head again, others
  that can push are, and the limit on turns that move nothing still applies
  ([#28233](https://github.com/hivecommons/hive/issues/28233)). A head whose
  commit messages must be rewritten is offered to nobody after the first report:
  the hive [carries it on](simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on).

On an issue, `no_work_needed` and `blocked` (each with a one-line `reason`) are
booked exactly as a relay's completion verdict is.

A `no_work_needed` on an issue whose `reason` is the worker's own failure (its
claim is not live, its push was rejected, its pull request could not be opened)
is not a finding about the issue, whether it comes from a lane worker or a relay
([#27695](https://github.com/hivecommons/hive/issues/27695)). It is booked as an
idle turn that left no pull request, and the release answers
`{"outcome":"idle"}` under `no_work`, without `withheld`. That report does not
ask the owner and does not offer to close the issue: the issue goes back on
offer after the usual hold for a turn without a pull request, and the turn
counts toward the simple workflow's limit of turns without one. When the worker
had pushed a branch named for the issue, the hive tries to open the pull request
from it ([contributor-relay.md](contributor-relay.md)). A `reason` that also
names what settled the issue ("already fixed by…", "merged PR #…") is still
booked as `no_work_needed`.

<a id="a-conflict-that-cleared-during-the-turn"></a>
A `no_work_needed` on a pull request handed out for its conflict alone is not a
finding either once GitHub shows the conflict gone, whether it comes from a lane
worker or from a relay's one-PR fix task
([#28105](https://github.com/hivecommons/hive/issues/28105)). Nothing is
recorded, the head is not withheld and nobody is asked. The lane release answers
`{"outcome":"no_work_needed","withheld":false,"resolution":"conflict_cleared"}`
under `no_work`, with the head GitHub showed as `head_sha`. The report is
recorded as usual when the pull request still conflicts, when GitHub cannot be
read or is still computing, when the hive knows of another defect (a red check,
a change request, a fix queued for another reason), or when checks on that head
were cut off.

In the [simple workflow](simple-workflow.md) every other report above also asks
the owner, and no clock puts the item back on offer. A pull request report asks at once,
unless `auto_merge.ci_rerun` is on: a `no_work_needed` report on a red head then
waits up to an hour for the hive's own re-run
([simple-workflow.md](simple-workflow.md)). An
issue report asks after the 90-second settle window, so the hive can verify and
close a `no_work_needed` issue itself first. A `blocked` report that starts with
an open issue or pull request of a repository this hive manages
(`<owner/repo>#<n> <why>`) does not ask at once: the issue waits for that item
and is offered again when it closes. A `blocked` report that names nothing the
hive can check — no item, no person, no outside event, no hive step — is
refused instead ([#29179](https://github.com/hivecommons/hive/issues/29179)):
a self-reference, an own-fix pull request, or a closed, missing or cyclic
blocker, is refused too, unless the reason also names a person's or owner's
action; that exception keeps the ordinary owner-question routing.
Nothing is written and no verdict withholds the issue, so it stays workable,
and the release answer says what to name instead; the turn is still booked as
an idle one, so the row is not instantly re-offered to the same phrasing. Two
limits keep that wait from lasting
forever ([simple-workflow.md](simple-workflow.md)): an issue still waiting after
14 days is asked about, with the item it waited for named, and a report whose
named item already waits on this issue, directly or through other issues
waiting on named blockers, is refused rather than parked.

Apart from that cleared conflict, either one is recorded against the head it was
reported on, in the claim ledger, for every role. Until that head moves the pull request is withheld from
the fix lanes with reason `pr_superseded` or `pr_no_work_needed` (the relay's
`no_work_verdict` key) instead of being offered to the next worker, the claim
endpoint refuses it `not_in_lane` with that `withheld_reason`, and the
websocket fix dispatcher skips it too (a person's reroute still goes out, and so
does the [base merge](simple-workflow.md#a-red-head-nobody-could-change-is-offered-again-when-its-base-moves)
the pull request author's own relay is offered once the base moved). A
`no_work_needed` record also lifts on the same head when a review newer than it
asks for changes, when the pull request starts to conflict with its base, or
when its checks settle with a different result; a re-run that ends the same way
is not new. CI that finishes red after a record written while it still ran lifts
it too. While the pull request still conflicts, is red or has changes requested,
the record ends after `governor.labels.stage.contributor_grace_online` (default
2h) in any case; each further report on the same head doubles that, up to 24
hours. While it stands and CI is red, a hive with `auto_merge.ci_rerun`
on re-runs the red runs itself, except ones somebody cancelled (see
[hive-merge](hive-merge.md)); otherwise a person does. The
release answer reports what happened under `no_work`: `outcome`, `withheld`,
`withheld_reason`, `head_sha`, and for a superseded report `superseded_by`,
`resolution` (`closed`, `parked`, `already-parked`, `suppressed`, `kept`,
`not-open`, or `unverified` on a hive with no forge client), `resolution_reason`
and `verified`. For a `no_work_needed` that was not recorded because its conflict
cleared, `resolution` is `conflict_cleared`. If the forge could not be read the answer carries `error` and
`withheld: false`: nothing is recorded and the pull request stays on offer, so
the next report is checked again. Every checked report is on the audit log as
`fixer-superseded-<resolution>`. A head the lanes do not know as a pull request
is never recorded, because a record with no head could not lift.

The lane table decides what work exists. It does not decide who may take it;
the grant check above still applies.

| Role | Lane | Where the work comes from |
| --- | --- | --- |
| `reviewer` | review queue | the ranked review queue (`GET /api/review/queue`), minus the heads the swarm has already judged (each PR is offered at the freshest head the hive knows: a push the stage engine booked after the enumeration snapshot re-heads the row, so a verdict for the older head no longer settles it and the old head's CI facts no longer withhold it, [#25983](https://github.com/hivecommons/hive/issues/25983)): a head whose current head carries a settled aggregate verdict is withheld with reason `review_settled` instead of being offered, while an unreviewed head or one whose aggregate is still being collected (`review_incomplete`) is offered. A head whose configured perspectives all have a verdict on file is withheld as `review_settled` before the aggregate is collected, because the verdict route would refuse every one of them as a duplicate; the claim a worker makes right before its turn applies the same rule ([#28079](https://github.com/hivecommons/hive/issues/28079)). The lane also applies the webhook re-reads made since the last evaluation cycle, so a pull request that was opened, pushed to or marked ready is offered without waiting for the next full listing. The merge gate finds a head's aggregate with the same lookup, so a head withheld as `review_settled` is never one the gate reads as `no-review-bundle` ([#26132](https://github.com/hivecommons/hive/issues/26132)). A head the swarm is already reviewing is withheld too, with reason `in_flight`, only while its dispatch is live under `review.pending_ttl` (`pending_since` present and `pending_expired` false) and its assigned agent is still able to work; an expired retained row or a row assigned to a paused, quota-exhausted or login-blocked agent does not withhold it, so `offerable_total` counts only heads a worker will take. Three more kinds of head are withheld, because a reviewer could review them in full and never have a verdict recorded ([#25950](https://github.com/hivecommons/hive/issues/25950)): a PR the stage engine has in a stage that does not wait on a reviewer (070 fixing, 071 needs-author, 072 returned-to-contributor, 085 needs-decision) is withheld with reason `review_stage`, unless the stage's only reason is `hive-signoff-attribution` (alone or as `adoption-stalled:hive-signoff-attribution`), which holds the merge and not the review ([#27633](https://github.com/hivecommons/hive/issues/27633)); a head with a failed gating check is withheld with `review_red_ci` (`native-queue-policy` does not count while `needs-human` is on, because that label alone keeps it red, [#26629](https://github.com/hivecommons/hive/issues/26629), and `Sign-off survives the squash` never counts); and, for the calling reviewer only, a PR it authored (unless it is a hive owner) is withheld with `review_own_pr` and a PR in a repository its `review.external_verdicts` grant does not cover with `review_not_granted`. A grant with no `repos` covers every repository the hive manages, so `review_not_granted` there means the grant enumerates repositories and has fallen behind the managed set; `GET /api/config/review` lists the gap under `external_verdicts.grant_coverage[].uncovered_managed_repos` ([#26099](https://github.com/hivecommons/hive/issues/26099)). The last three are the verdict route's own `red_ci`, `author_self_review` and `unauthorized` refusals, decided by the same code, so the lane never offers a head the route would refuse for a reason that holds as long as the head does. A head whose required checks are still running is withheld with `review_checks_running` until they finish, unless `review.spare_ci_pending` allows it ([#27819](https://github.com/hivecommons/hive/issues/27819)). The wait ends after `review.checks_max_wait`, and checks that need somebody's approval to start (GitHub's held workflow runs, Prow's `needs-ok-to-test`) do not count: see [review-swarm.md](review-swarm.md#spare-slots-on-ci-pending-heads-reviewspare_ci_pending). A PR the stage engine has not staged yet is offered. A `rate_limited` refusal is about the clock, not the head, and withholds nothing. The claim endpoint applies the same rules for the same caller, so a withheld head is refused `not_in_lane` (with `withheld_reason`) rather than handed out behind the listing's back. |
| `scanner` | issue lane | the issues the Activity Monitor shows in its actionable band — `stage/010-actionable` (or `stage/015-triage-needed`, from which the scanner claims exactly as from 010), unclaimed and uncovered — the same computation the board uses, not the role's `lane_keywords` / `detect_keywords`; PLUS the board's stage-070 fixing PRs (review changes-requested, conflicts/needs-rebase, red checks) and, scanner only, claimed-stage issues whose claim lapsed (`source: stale_claim`), both read from the board's own rows and classified by the one admission ladder |
| `quality` | issue lane | actionable issues in the quality lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `ci-maintainer` | CI queue | open pull requests (the hive's own held ones included; a held PR a person opened and forward-merge sync branches are left off) whose checks are failing or unstable and whose red the hive has not triaged as unrepairable or already taken for its own fix, newest first, from the same actionable snapshot the review queue reads |
| `architect` | issue lane | actionable issues in the architect lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `outreach` | issue lane | actionable issues in the outreach lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `guide` | issue lane | actionable issues in the documentation lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `operations` | issue lane | actionable issues in the operations lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `telemetry` | issue lane | actionable issues in the telemetry lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `sec-check` | issue lane | actionable issues in the sec-check lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `experimenter` | issue lane | actionable issues in the experimenter lane, plus the board's stage-070 fixing PRs every issue role reads (review changes-requested, conflicts/needs-rebase, red checks — see the issue-lane sources above) |
| `supervisor` | none | the supervisor manages the fleet and is never runnable by a Clanker |
| `strategist` | cadence | the role's due turns: the lane offers ONE turn item while the governor's cadence for the role allows a turn to start and nothing while it holds the role (see [Producer turns and the governor's cadence](#producer-turns-and-the-governors-cadence)) |
| `dedupe` | cadence | the role's due turns, each one repository-wide duplicate consolidation; the lane follows the role's own governor cadence although its class is `resolves` (see [The cadence lane](#the-cadence-lane-a-producer-turn-as-one-lane-item)) |
| `redteam` | cadence | the role's due turns: the lane offers ONE turn item while the governor's cadence for the role allows a turn to start and nothing while it holds the role (see [Producer turns and the governor's cadence](#producer-turns-and-the-governors-cadence)) |
| `brainstorm` | none | advisory and cadence-kicked, with no separable work stream |
| `hive-doctor` | none | a diagnostic wrapper, not an agent role with queued work |

A role whose agent is configured but not named in this table resolves to an
issue lane by its `lane_keywords` and `detect_keywords`, or by its lane label
when it configures none. It is not refused. A role whose agent is disabled, or
a role that is not configured on this hive, has no lane.

A role with no lane answers `409` with the table's `reason` instead of an empty
`200`, which would read as "nothing right now". A role with no lane has nothing
ever. A `cadence` lane answers `200` always: one offerable item while a turn is
due, zero while the cadence holds the role, with the `cadence` block saying
when the next turn is — the same shape every other lane's "empty because
withheld" answer takes.

## Priority items: what is handed out first

The owner's rule (hivecommons/hive#26224): an item with a star, an issue an
end-user customer opened, or an item marked high priority is worked on before
the rest. The hive has one definition of such a **priority item**
(`pkg/github/priority_items.go`), and an item is one when any of these holds:

| Reason (`priority_reasons`) | What makes it true |
| --- | --- |
| `starred` | A dashboard user whose role counts starred the row in the Activity Monitor. Stars are kept per user, so by default only the stars of users holding the `owner` role on this hive count; a `merger`, `read-write` or `read` user's star stays a personal pin unless `star_roles` lists that role. The role is resolved the way the dashboard authorizes that user's own requests: the hive's access list (`dashboard.authorized_users`) when it names the user, read live, so a removed or demoted user's stars stop counting at once (a hub-hosted hive's list is the hub's own, owner first, delivered on every heartbeat); otherwise, on a hive whose access list is not the gate (hub-proxied or open), the role the request path last established for that user, which on a hub-hosted hive is the hub's verified role header, noted each time the user's board reads or sets stars and trusted for as long as a dashboard session lasts (30 days); on a standalone hive that enforces its access list, a user the list does not name counts for nothing. |
| `end_user` | The issue was opened by a person the Customers store tags `end-user`. An issue carries it, and so does a pull request that closes such an issue (see the paragraph below the table). |
| `high_priority` | The item carries a label that counts as high priority: `priority/high`, plus every label `governor.labels.priority` maps to `urgent` or `high` (`priority/critical-urgent` and `priority/important-soon` with the default mapping). |
| `unblocks` | An open item is blocked and waits for this one ([#29179](https://github.com/hivecommons/hive/issues/29179)), whatever repository of the hive it is in. A blocked item that is on hold marks nothing. |

A pull request also takes the reasons of the open issues it closes
([#26447](https://github.com/hivecommons/hive/issues/26447)). A
closing link in the same repository counts: GitHub's closing reference, or a
`Fixes`, `Closes` or `Resolves` keyword. A `Refs` link, a title reference or a
mention gives nothing, and neither does an issue that is closed. The reason
keeps its name, so a pull request that closes an end-user's issue carries
`end_user`. The hive works this out on every stage-tracker build, so a mark an
issue gains or loses reaches its pull request with the next build. There is no
separate switch: it follows `hub.priority_items` and the switch of each
signal. `unblocks` has no switch of its own either.

One more reason, `offer_past_limit` (`PriorityReasonOfferPastLimit` in the same
file), is internal to the lanes and does not follow `hub.priority_items`: an
author-owned rework row on offer past `hub.pr_wait_offer_limit` is stamped with it
and handed out first whatever the rule says, so the next worker that frees up
takes it instead of the offer resting behind newer work.

What it changes, and what it does not:

- **Order only.** A lane first decides what it may offer, exactly as before:
  grants, holds, claims, the admission ladder, the review and merge gates. The
  priority items among the offerable rows are then listed first. A starred
  item the hive withholds stays in `withheld` with its reason, and its claim
  is still refused.
- **Issue lanes** (`scanner` and the other issue roles): actionable issues,
  fix-queue pull requests and returned author-owned pull requests are ordered
  as before, then the priority items of that list move to the front, each
  class keeping its own order. A pull request used to carry no priority at
  all and queued behind every human-filed issue.
- **Reviewer lane**: the offerable heads keep review-queue order inside each
  class, priority heads first. Among the ordinary heads, members of a merge
  train are listed after heads outside trains while more than
  `outside_trains_threshold` pull requests outside trains wait in the
  repository; this lane withholds nothing for a train
  ([outside merge trains first](hive-merge.md#outside-merge-trains-first)).
  The page is cut after the ordering, so a starred head is on the first page
  however deep it sits in the review queue.
- **Relay issue selection** (a relay's `ready` on the websocket): the
  admissible issues keep their order inside each class, priority issues
  first, right after the operator's queue pin. A relay is handed one issue
  per ask, so the guard below is a count here: after `ordinary_after`
  priority issues in a row were handed out for a role, the next ask is
  offered an ordinary issue first. The count is kept in memory and starts
  again when the hive restarts. The fix queue does not read the mark yet.
- **The row says why.** Each row of the issue lanes and the `reviewer` lane
  carries `priority: true` and `priority_reasons`, and each
  `GET /api/stage-tracker` row carries `priority_reasons`, so the board can
  show the same answer the lanes order by. The `ci_queue` (ci-maintainer)
  lane stamps neither field yet.
- **Workers keep it.** `lane_claims_order` treats a run of priority rows as
  its own tier, so the per-worker spread shuffles inside the run and never
  across it. A worker script older than this change still shuffles the whole
  lane; update the workers with the hive.

Ordinary items are not starved. After every `ordinary_after` priority rows
(default 3) the lane lists one ordinary row, in its usual order, so the k-th
ordinary row is never later than position `k * (ordinary_after + 1)` however
many items are starred. A claimed row stays on the listing with its holder, so
with several workers on a lane about one worker in four takes ordinary work
while priority work is queued. A lone worker still takes the priority rows
ahead of it first, a few at a time.

All of it is a setting, under `hub.priority_items`:

| Key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Turns the rule off: no row is marked and every lane keeps its earlier order. |
| `stars` | `true` | Whether a star makes an item a priority item. |
| `star_roles` | `[owner]` | Whose stars count, by dashboard role (`owner`, `merger`, `read-write`, `read`). `[]` means nobody's. |
| `end_user_issues` | `true` | Whether an end-user customer's issue is a priority item. Off, such an issue keeps the place the earlier ranking gives it (it already leads the issue order) but is not marked as a priority item. |
| `min_label_priority` | `high` | The lowest `governor.labels.priority` level whose labels count: `urgent`, `high`, `medium` or `low`; `off` takes no label from that mapping. |
| `labels` | `[priority/high]` | Further labels that count. `[]` adds none. `hold` is refused: a hold is hands-off, never a priority. |
| `ordinary_after` | `3` | The starvation guard: one ordinary row after this many priority rows. `0` lists every priority row first. Range 0 to 1000. |

```yaml
hub:
  priority_items:
    star_roles: [owner, merger]
    labels: [priority/high, customer-escalation]
    ordinary_after: 4
```

A change takes effect on the next lane build (an issue lane is rebuilt at most
every 5 seconds) and the next stage-tracker rebuild; no restart is needed.

The hive's own agents are kicked with the same order: priority items lead its
issue list. Merging reads the mark too: among the ready pull requests waiting
on a base, a starred or high-priority one leads, and an end user's comes before
an ordinary one of the same standing (see "Merge order" in `hive-merge.md`);
there is no `ordinary_after` guard there. Not covered yet: the hive fixer's
kick order does not read the mark (hivecommons/hive#26234).

## The claim contract

Every Clanker entrypoint — the reviewer farm, the scanner worker, and any
future lane worker — claims through ONE shared client,
`bin/lib/lane-claims.sh`, against ONE hub surface, the `role-work` claim
registry. The contract that client implements, for every role's lane
(issues, review, CI):

1. **Scale.** A scaler reads a role's offerable depth, the lane answer's
   `offerable_total` (hivecommons/hive#25681), never the raw lane size, and
   a role at zero replicas loses nothing: a claim is bookkeeping with a TTL,
   the work itself stays in the lane. A claim taken through this contract
   does NOT remove its item from `offerable_total`: the item stays in
   `items`, marked `claimed_by`/`claim_expires_at`, so the holder can renew
   or release it (see the lane description above). A scaler that wants the
   depth no worker is already on subtracts the items carrying a live
   `claimed_by`.
2. **Claim.** Acquire through the hub before doing any work: exactly one
   runner can hold an item, keyed `login#instance` so the many workers
   sharing one login serialize too.
3. **Unique work.** Two runners never work the same item: a lost race
   answers `409` and the worker picks the next item.
4. **Release.** The holder releases explicitly on success, failure and
   abort, so the item is immediately offerable again — except a rework head
   the lane has given up on: after the no-progress bound above, or one
   release with `reason: not_writable`, the head is withheld as `no_progress`
   and a claim of it answers `not_in_lane` until the head moves.
5. **Timeout.** The claim is a lease: renewed by the holder's heartbeat at a
   third of the TTL the hub granted, and when the holder disappears the
   lease lapses and ANY runner may take the item. On the review lane a dead
   holder's late verdict is refused as `409 stale holder` so it cannot
   double-post (see [Deliver an outside review verdict](#deliver-an-outside-review-verdict));
   the other lanes have no result-submission route to refuse.

The library is mechanics only. The policy around a classification belongs
to each entrypoint. Both shipped entrypoints fail closed: when the hub claim
cannot be confirmed, the reviewer farm and the scanner worker start no turn
and ask again later.

## Claim an item

Claims are keyed by role, repository and item number, and are held without
renewal for `hub.clanker_lane_claim_ttl_s` seconds (default 60, floor 15; the
lane answer's `claim_ttl_s` reports the live value, and so does every claim
and renew answer). The claim is the only thing keeping an item away from
other workers, so the lifetime is short: a worker that dies without releasing
strands its items for at most this long. A running worker renews at a third
of `claim_ttl_s`. A hive.yaml hot reload applies a changed value to the next
claim or renew. The claim record outlives the process that took it: a lane
row reports `claimed_by` and `claim_expires_at` whenever the ledger holds a
record, so a worker can tell a real holder (a future expiry) from a stale
record (a past expiry, which the next claim takes over) without attempting a
claim and being refused.

A caller that runs several workers behind one login (a reviewer farm, a
scanner worker fleet) sends its worker id as `instance` on every claim, renew
and release. The holder is then `login#instance`, so the registry serializes
the fleet's workers and not just its logins: without it, every pod's claim of
the same item arrives as the same holder, the second claim answers `renewed`
instead of `held`, and both run the same turn. A caller that sends no
instance keeps the one-holder-per-login behaviour. The instance is 1-64
characters of letters, digits, dots, underscores or dashes; anything else is
refused with `400` rather than silently dropped.

The claim has a full lifecycle, not just an acquisition:

- A worker that dies mid-turn stops renewing, and its claim is gone the
  moment the TTL lapses: the next claim of that item succeeds immediately —
  expiry-based takeover, no operator action and no manual cleanup. With the
  default configuration the TTL is the bound on how long a dead holder can
  keep an item away, which is why it is short by default; when the TTL is
  configured longer than the presence window, a holder that has stopped
  renewing and has no live presence is released sooner, with reason
  `holder_not_live` (see above). Until something prunes it, the lapsed
  record stays on the row with its past `claim_expires_at` — a stale record,
  visibly takeable. The next claim, renew or release of ANY item prunes every
  lapsed record, so the row may read `claimed_by` `-` for an item that is
  takeable; either way a claim of it succeeds.
- A reviewer-farm worker's verdict (`POST /api/contribute/review-verdict`)
  carries its `instance` and `role`, and the hive checks them against the
  lane claim: a STALE holder — a worker whose claim expired after it died
  and whose item another worker of the SAME login took over — has its late
  verdict refused with `409 stale holder` instead of racing the new holder's
  turn. The live holder's verdict is accepted, a verdict with no instance
  keeps today's claim-free behaviour, and a claim held by a different login
  never refuses a verdict (the check runs after the verdict grant and names
  no other contributor's holder).

```bash
# take, or renew your own, one item
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42,"instance":"pod-a-worker-1"}' \
  "$HIVE_URL/api/contribute/role-work/claim"

# extend your claim while the turn runs
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42,"instance":"pod-a-worker-1"}' \
  "$HIVE_URL/api/contribute/role-work/renew"

# release it when the turn ends
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"reviewer","repo":"owner/name","number":42,"instance":"pod-a-worker-1","outcome":"completed"}' \
  "$HIVE_URL/api/contribute/role-work/release"
```

Every answer carries `ok` and `status` and, when a claim exists, `claim`. The
status is one of:

- `claimed`: this caller now holds it.
- `renewed`: this caller already held it and the expiry moved.
- `held`: another worker holds it. The answer is `409` and names `held_by` and
  `expires_at`.
- `not_held`: there was no claim to renew or release.
- `item_gone`: on a renew, the claimed item is no longer open work - it closed
  or merged. The answer is `409` and the claim is released by it, with reason
  `item_gone` in the release audit, so it stops counting against the worker's
  capacity and the login's `max_runners` at once (hivecommons/hive#25952).
  The lane listing and the cleanup tick release such a claim the same way
  even if the worker never renews. An item counts as gone only when the last
  enumeration ran after the claim was taken, is not a copy restored at startup
  or a last-good copy for the item's repository, lists something open, does
  not list the item, and the role's lane no longer carries it either. An item
  that is still enumerated - a judged head, a pushed head whose checks are
  running, an issue the hive withholds - keeps renewing until the holder
  releases it, and so does an item whose lane could not be read (no status
  snapshot yet, a tracker build failure, a review-queue read error): a claim
  is released only on a positive answer from both halves, never on a failed
  read. `bin/lib/lane-claims.sh` keeps beating on a status it does not
  know, and its next heartbeat answers `not_held`, which stops it.
- `backing_off`: on a claim, the item's previous holders vanished mid-work
  more than once. The answer is `409` with `not_before` and `attempts`; pick
  another item.
- `not_in_lane`: the item is not in the role's lane now. On the reviewer lane,
  an item that is in the review queue but withheld from the caller also
  answers `not_in_lane`, with `withheld_reason` set to the code its row carries
  under `withheld` (`review_settled`, `in_flight`, `review_stage`,
  `review_red_ci`, `review_checks_running`, `review_own_pr`,
  `review_not_granted`) and a `reason` that
  says why. Skip the item rather than retry the claim: it comes back on its
  own when its head or stage changes. On an issue lane, a pull request an open
  stack pull request carries at its current head, fixing rows included, is
  refused `not_in_lane` with `withheld_reason` `in_flight` and a `reason` that
  names the stack pull request
  ([#28122](https://github.com/hivecommons/hive/issues/28122)). The claim
  endpoint refuses it to the current holder too, so claiming again does not
  extend a claim on a pull request that has become carried. The renew endpoint
  does not check for a carry: the holder can still extend its claim there. New
  claims stay refused until the stack pull request closes or drops it, or its
  head moves past the carried one. Also on an issue lane, a
  pull request a fixer
  already released as `superseded` or `no_work_needed` answers the same way
  (and so does one on the CI lane, released as either of those, `not_writable`
  or `blocked`),
  with `withheld_reason` `pr_superseded` or `pr_no_work_needed`, until its
  head moves. A withhold from a `no_work_needed` release also lifts on the same head when a
  newer review asks for changes, the pull request starts to conflict with its
  base, or its checks settle with a different result, and it ends on its own
  while the pull request still needs work (see the `no_work_needed` outcome).
  An issue the listing withholds because a person has
  claimed it (`human_claim`) or because an open pull request already covers
  it (`open_pr_claim`, `open_pr_linked`, `covering_pr_stalled`) answers
  `not_in_lane` with that `withheld_reason` too, so a worker cannot start a
  second fix for it. Neither check looks at whose login holds the claim or
  opened the pull request: a person and a worker can share one login. The
  worker that already holds the item is renewing and is not refused for the
  pull request it opened itself.
- `no_lane`: the role has no work lane.

Only one worker can hold an item at a time, and a renewal or release by anyone
else is refused by name. The claim registry is a durable ledger
(`clanker-lane-claims.json` in the hive's contributors data directory, which
must exist when the role-work surface is first used — otherwise the registry
stays in memory for that process; it is loaded then and re-read under a file
lock on every claim, renew and release), so a
claim survives a hive restart and every process sharing that directory refuses
the same holders — a lane GET can no longer report `claimed_by` `-` while the
claim POST answers `held` (hivecommons/hive#25906).

## When a worker route fails

The worker routes are `POST` and `GET /api/contribute/worker-presence`,
`GET /api/contribute/role-work` and `POST /api/contribute/role-work/claim`,
`/renew` and `/release`. A fleet calls them from one GitHub login, often in
the same second, so how they fail matters more than for a route one person
calls.

What the hive itself answers:

| Status | `reason_code` | Meaning | What a worker does |
|---|---|---|---|
| `429` | `identity_rate_limited` | GitHub is rate limiting the hive's check of the caller's token. The credential was not rejected. | Wait `Retry-After` seconds (also in `retry_after_s`), then ask again. |
| `502`, `503` | `pull_request_unreadable` | Adjudication lane only: the pull request could not be read from GitHub. On a claim (`503`) nothing was taken; on a verdict (`502`) nothing was written and the claim is kept. | Claim: wait `Retry-After` seconds or take another item. Verdict: release again. |
| `503` | `identity_unavailable` | GitHub could not be reached, or answered something that is neither a login nor a rejection. The credential was not rejected. | Same. |
| `500` | `review_state_unreadable` | The review verdicts or dispatch state could not be read, so the reviewer lane cannot be computed, or the adjudication lane's work list could not be read. (A work list the hive has not written yet after a start is not this: the lane answers `200` with no items and a `reason`.) A claim answers this instead of `not_in_lane`: the item was neither taken nor refused, and the cause is in the hive's log, not the answer. | Back off; an operator has to repair the file named in the hive's log. |
| `500` | `internal_error` | The handler hit a bug. | Back off and report it; the hive's log has the detail. |
| `401` | (none) | No credential, or GitHub rejected it. | Do not retry with the same token. |

A token GitHub has verified keeps its login for up to 15 minutes past its
15-minute cache lifetime while the re-check cannot be answered (GitHub rate
limiting the check, or unreachable), so `identity_rate_limited` and
`identity_unavailable` are answered only for a token with no recent
verification: a farm's renews and heartbeats are not all refused each time
the check falls due. A re-check GitHub answers 401 for ends the login at once
([#26188](https://github.com/hivecommons/hive/issues/26188)).

A reviewer claim does not rebuild the review queue: it builds the one entry
it asks about, and an item another worker holds is answered `held` from the
claim store alone. A heartbeat that names the item its own instance holds
renews that claim (`claims_renewed` in the answer); the instance is the
heartbeat's `claim_instance` when it sends one (the farm's presence instance
`worker-<id>` is not the `<host>-worker-<id>` it claims under), else its
presence `instance`. The shared claim
client asks an unanswered renewal again after 2 seconds, three tries in all
per heartbeat tick (`LANE_CLAIMS_RENEW_TRIES`, `LANE_CLAIMS_RENEW_RETRY_S`),
so one lost renew call does not lapse a claim under a live worker.

Every one of these is JSON with `ok: false`, a sentence in `error` and the
code in `reason_code`. The claim answers keep `reason` for their sentence, so
the code has its own field. A claim's own `429` is still `status: "at_cap"`:
read `status` or `reason_code`, not the status code alone, to tell the two
apart.

The hive checks a token against GitHub once and trusts the answer for 15
minutes (a rejected token is remembered for 5 minutes, a check GitHub could
not answer for 60 seconds). Workers that present the same token while that
one check is running wait for its answer instead of each making their own, so
a fleet that starts together costs one `GET /user`. A revoked token is
refused within the same 15 minutes as before.

### Telling the hive's answer from the proxy's

On a hosted hive every `/api/contribute` request first passes the hosted
Ingress, which asks the hub who is calling before it forwards anything. If
the hub does not answer that question with a plain yes or no (it is
restarting, slow or unreachable), the Ingress fails the worker's request with
its own `500` and the request never reaches the hive. That answer is an HTML
page naming the proxy, not JSON, and carries no `reason_code`.

The hive logs every 5xx it answers on a worker route, once, at error level:

```
worker route answered 5xx route="POST /api/contribute/role-work/claim" status=503 reason=identity_unavailable detail="..." instance=pod-7-worker-2 login=alice duration_ms=10012.4
```

So a `500` in a worker's log is the hive's when the body is JSON with a
`reason_code` and the hive's log has a matching `worker route answered 5xx`
line, and the proxy's when the body is HTML and the hive's log (and its
request log, which records every request it served) has nothing for that
second. Look at the hub and the ingress controller for the second kind.

A `503` the hive answers on these routes reaches a worker on a hosted hive
with its status but not its body: the hosted Ingress replaces the body of a
502 or 503 with the "hive unavailable" page. A worker backs off on the status
alone there; the reason is in the hive's log.

## Record the result

The claim lifecycle is bookkeeping, not a result store. The result goes where
the hive already records results for that role:

- **reviewer lane:** `POST /api/contribute/review-verdict`, described below.
- **CI queue:** the pull request itself: the claimant commits the fix and
  pushes it to the PR's head branch **with its own login**, and the checks on
  the new head are the record. The claim issues no push credential, so the
  grantee must already be able to push to that branch (see
  [who can push](#point-clankers-at-ci-work)).
- **issue lane:** the forge, through the contributor identity's pull request
  and the issue's own state.

## Run a reviewer farm

`bin/reviewer-farm.sh` runs several lane workers on one machine. Each worker
runs in its own detached tmux session, so closing the terminal does not stop
it. The farm serves two roles: the default `reviewer` works the review queue,
and `scanner` (chosen with `start --role scanner` or
`HIVE_REVIEWER_FARM_ROLE=scanner`) works the scanner role-work lane — the same
ranked `GET /api/contribute/role-work?role=scanner` surface the relay claims
from, which serves actionable issues (no head on the row) and fix-queue or
author-owned rework pull requests (a head on the row). The role resolved at
`start` is embedded in every worker command the farm spawns, so
`start --role scanner` and the environment variable are equivalent entry
points; `status` reports the recorded role either way. A running farm cannot
change role: the sessions already running carry their role in their spawn
command, so `start --role scanner` over a live reviewer farm refuses and
names the running role instead of rewriting the recorded one — `stop` first,
then start the other role.

Each turn has a directory of its own for clones and temporary files. It is the
turn's `TMPDIR`, the prompt names it, and the worker deletes it when the turn
ends ([#29083](https://github.com/hivecommons/hive/issues/29083)).
A `scanner` turn that failed may hold work that was not pushed, so its files
stay until the next turn starts. An agent that clones into `/tmp` anyway leaves
the clone there: in a container that runs one worker and nothing else, set
`HIVE_REVIEWER_FARM_SWEEP_DIR=/tmp` to clear leftover git checkouts from it
after each turn. It is off by default, and the reviewer manifest of
`bin/clanker-worker-k8s.sh` sets it.

```bash
bin/reviewer-farm.sh gate
bin/reviewer-farm.sh start --workers 4
bin/reviewer-farm.sh start --workers 4 --role scanner
bin/reviewer-farm.sh status
bin/reviewer-farm.sh stop
```

Each worker re-checks `GET /api/contribute/role-trust` on every cycle and
refuses to start, or to continue, when the answer is not `allowed:true`. A
grant removed in the dashboard therefore stops new work on the next cycle with
no hive restart and no farm restart. After the gate, a reviewer worker reads
its lane from `GET /api/contribute/role-work?role=reviewer`, atomically claims
one PR, runs one reviewer turn, and releases the claim if the turn fails.

The lane, not the ranked review queue, is where a worker looks for work. The
queue (`GET /api/contribute/review-queue`) lists every open PR and ranks
reviewed heads above unreviewed ones within a class, so a worker that read one
page of it and filtered locally could be handed a page of settled heads while
claimable ones sat past the cutoff, never seen
([#25953](https://github.com/hivecommons/hive/issues/25953)). The lane lists
only the heads a reviewer can still claim, in the queue's order after
[priority items](#priority-items-what-is-handed-out-first) and with merge-train
members behind heads [outside trains](hive-merge.md#outside-merge-trains-first),
and it is the same list `offerable_total` counts, so what the autoscaler
scales the pool on is what a worker will take. A worker reads up to
`HIVE_REVIEWER_FARM_QUEUE_LIMIT` rows of it (default and maximum 200, the
hive's page cap). A scanner worker reads the scanner role-work lane instead, skips the rows a
live holder already claims (`claimed_by`), and kicks one scanner turn per
claimed item against `src/policies/scanner.md` — the policy default follows
the role, and an explicit `HIVE_REVIEWER_FARM_POLICY` still wins.

The farm's claim is TWO locks. The local `mkdir` ledger under its state
directory serializes the workers on that machine; the hive's `role-work`
claim (`POST /api/contribute/role-work/claim`, carrying the worker's instance
id, see [Claim an item](#claim-an-item)) serializes the whole fleet. The
worker takes the local lock first, then the hub's: a `409 held` means a worker
on another machine owns the PR, so it releases the local lock and takes the
next row.

The hub claim fails closed. If it cannot be confirmed (the endpoint is
unreachable, answers 5xx, or answers anything that is not a held claim), the
worker releases its local lock, starts no turn on that row, logs `could not
claim owner/name#N: <why>; not starting the review without a confirmed hub
claim` (a scanner worker says `the scanner turn` in place of `the review`),
and tries the next candidate in the same pass. One pass spends at most
`HIVE_LANE_CLAIM_PASS_TRIES` (default 3) unconfirmed claims; only a pass that
confirmed no claim at all backs off, and the next pass reads the lane again.
A `409 held` is an answer, not a failure, and never counts toward the
backoff. The local ledger is per machine, so a turn
started on it alone is a turn every other pod may be running too: when 20
pods restarted while the hive answered 500 for a minute, 11 of 22 claims were
local-only and 7 pods reviewed one head at once (hivecommons/hive#25963). The
backoff doubles from `HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC` to
`HIVE_REVIEWER_FARM_CLAIM_RETRY_MAX_SEC`, each wait adds a random
0..`HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC` seconds, and every worker waits
a random 0..`HIVE_REVIEWER_FARM_START_JITTER_SEC` seconds before its first
poll, so workers that start or back off together do not all poll and claim in
the same second.

Workers do not walk the lane in the same order. Every worker reads the same
listing, so walking it top-down made a whole fleet ask for the first row at
once: 15 workers logged 82 refused claims and 42 unanswered ones in 30
minutes, and 9 of them sat idle beside 9 unclaimed heads, waiting up to 130
seconds on one held row (hivecommons/hive#26132). `bin/lib/lane-claims.sh`
(`lane_claims_order`) now gives each worker its own walk: the hive's priority
tiers (`priority`, `end_user`, `priority_tier`) stay in the hive's order, and
inside a tier the rows are ranked by a hash of the worker's instance id and
the row, so the order is stable for one worker and different between workers.
`priority` is the hive's mark for a [priority item](#priority-items-what-is-handed-out-first):
without it in the key every reviewer lane row, and every PR row of an issue
lane, was one tier, so a starred PR was as likely to be walked last as first
(hivecommons/hive#26224). A row the
worker's own instance still holds comes first and is renewed.
`HIVE_LANE_CLAIM_SPREAD=0` walks the listing exactly as the hive returned it.
`bin/scanner-worker.sh` uses the same order and the same per-pass rule.

Two cases still run a turn on the local lock alone, each with a logged
warning. A hive old enough to ignore the worker instance answered the claim
but cannot serialize one login's workers whatever the farm does; upgrade it.
And `HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1` is the explicit
single-machine mode, off by default: set it only when every worker of the
login runs on one machine and shares one state directory, never on a pod
fleet.

A scanner worker takes neither escape hatch. A scanner turn's result lands
on the forge — a pushed PR head, a relay comment — and nothing refuses a
duplicate there, so `HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK=1` stays a
reviewer-role opt-in and a scanner turn never starts on a claim the hive did
not confirm (the instance-unaware exception above still applies to both
roles: an older hive that answered cannot serialize the login's workers
whatever the farm does, and the local ledger is still the best serialization
it offers).

After the turn the farm checks delivery for itself. The verdict client's exit
status is seen only by the agent, so the farm gives each turn a delivery log
(`HIVE_REVIEW_DELIVERY_LOG`, under the state directory) that
`bin/hive-review-verdict.sh` appends one line to per outcome. A turn is
`finished`, and its hub claim released as `completed`, only when that log
holds a delivered (or duplicate) verdict for the turn's PR and no perspective
was left undelivered. An agent that exits 0 after a refused or unreachable
POST, or without running the client at all, is logged as `NOT DELIVERED`, its
claims are released, and the hub release carries the outcome `not_delivered`.
An agent that itself failed is released as `failed`. A scanner turn is exempt
from the delivery check: it delivers no verdict — its result is the forge
change itself — so the agent's exit status ends the turn, exactly as
`bin/scanner-worker.sh` treats it, and a finished scanner turn also releases
its LOCAL claim with the hub claim instead of holding it for the CLAIM_TTL.
A scanner turn on a pull request with nothing left to push reports that on
release instead of exiting as a silent `completed`, which the hub only
records: the prompt names a per-turn outcome file, the agent writes one line
to it (`superseded <owner/repo>#<n>` for a change that already landed through
that merged pull request, `no_work_needed <one-line why>` when nothing is
needed at this head, `not_writable <what is owed>` when it still needs a push
the worker may not make, and on an issue `no_work_needed <why>`,
`blocked <owner/repo>#<n> <why>` when it waits for that open item, or
`blocked <why>` — the same words `bin/scanner-worker.sh` reports), and the hub
release carries that
outcome. A turn that finishes a complete draft without a push (it adds the
missing description and marks the draft ready) writes nothing to that file: the
ready pull request is its result. The hive verifies a superseded report against
the forge and withholds the head from the fix lanes, so the row is not re-offered — to
another worker, or back to the same one on its next poll — for another full
turn over work already judged done.

A worker that is stopped signs off. On SIGTERM or SIGINT it stops its
heartbeat and claim-renewal loops, ends the agent turn it is running
(SIGTERM, then SIGKILL after `HIVE_REVIEWER_FARM_AGENT_STOP_GRACE_SEC`),
releases its hub claim with the outcome `stopped`, and tells the hive it is
leaving so its presence row is removed at once. The hive-facing part is
bounded by `HIVE_REVIEWER_FARM_SIGNOFF_TIMEOUT_SEC` whether or not the hive
answers; what could not be confirmed lapses on the hive's own clocks. A pod's
`terminationGracePeriodSeconds` must be at least the two bounds together (13
seconds at the defaults), and the pod's entrypoint must `exec` the farm so the
signal reaches it. The presence lifetime is the backstop for a worker that
could not sign off (an OOM kill, a lost node): three missed heartbeats, 90
seconds at the default 30 second interval.

On Kubernetes a reviewer worker (and a scanner worker, which also pushes to
branches under a prefix and opens pull requests from them) can run with its
credentials in a separate pod: with `HIVE_CLANKER_BROKER_URL` set, the worker
and the agent it starts hold no hive, GitHub or model credential and reach all
three through a broker that enforces an allowlist. It is opt-in and off by default; see
[ClankeR isolation](clanker-isolation.md).

The hive decides which heads are reviewer work, once, for the listing, the
count and the claim. A head is on the lane when it is unreviewed (`reviewed`
false), or when the hive marks it `review_incomplete`: every perspective that
reported approved and the head still owes the rest. `reviewed` alone is not
enough, because the hive sets it as soon as one perspective is recorded. A head
every perspective reported on is settled and is not offered again, whatever its
`confidence_score`; that score is lowered by findings and capped by a
changes_requested verdict, so it is not a coverage count. `GET
/api/contribute/role-work?role=reviewer` offers only the claimable heads,
reports the settled ones under `withheld` with reason `review_settled` and the
ones with a swarm dispatch still live under `review.pending_ttl`
(`pending_since` present and `pending_expired` false on the queue, with the
dispatched agent still able to work) under
`withheld` with reason `in_flight`, and its `offerable_total` counts the
survivors; expired retained rows and rows assigned to a paused,
quota-exhausted or login-blocked agent do not withhold the head, so a replica
autoscaler reads real demand rather than queue size.
The lane also withholds, with a named reason, the heads no verdict could be
recorded for: PRs out of a review stage (`review_stage`), heads with a failed
gating check (`review_red_ci`), the caller's own PRs (`review_own_pr`) and
repositories outside the caller's verdict grant (`review_not_granted`); see
the lane table above.

On top of the lane a worker applies only what is its own to know. It skips
rows outside `HIVE_REVIEWER_FARM_REPOS` and, for a non-owner, rows its own
login authored (the lane row carries `author`). It passes over a row another
worker holds, which is a row whose `claimed_by` is set and whose
`claim_expires_at` is still ahead, without spending a claim call on it. A row
whose `claim_expires_at` has passed carries a lapsed record, not a holder: the
hive prunes it on the next claim, so the worker takes the row instead of
skipping it. The worker reads the expiry in both shapes the hive has sent,
UTC (`2026-12-22T13:30:00Z`) and a local offset (`2026-12-22T08:30:00-05:00`),
with or without fractional seconds. Another holder's record whose expiry is
absent or cannot be read is held, never lapsed: a parse that accepted only the
`Z` form once read every live claim as lapsed and sent workers after rows
other workers held. A record the worker's own instance left behind is retaken
at once, whatever its expiry, because the hive answers a holder's own claim as
a renewal. The worker
still applies the `reviewed` / `review_incomplete` checks and the in-flight
skip — `pending_since` present with `pending_expired` false or absent —
to a row that carries those fields, which is the review-queue shape another
role reads. A lane row carries neither, so a farm pointed at a hive that
predates the lane's `in_flight` rule or its `author` field cannot skip those
heads itself: upgrade the hive with the farm.

A farm can also be pointed at one kind of work by the lane's `source` field
(hivecommons/hive#26190). The scanner lane lists new work on issues
(`issue_lane`) and claimed-stage issues whose claim is no longer live
(`stale_claim`) beside pull requests that need finishing (`fix_ci`,
`fix_review`, `fix_conflict`, `rework_author_owned`); a reviewer lane row is
`review_queue`.
Three optional settings, all empty by default, which is the behaviour above
with the listing untouched:

- `HIVE_REVIEWER_FARM_SOURCES` is an allowlist: only rows whose source is
  listed are taken.
- `HIVE_REVIEWER_FARM_SOURCES_EXCLUDE` is a denylist: rows whose source is
  listed are never taken. It wins over the allowlist.
- `HIVE_REVIEWER_FARM_PREFER_SOURCES` changes the order only: rows of the
  first source named are tried first, then the second, then every other row.
  Nothing is dropped, so a worker still takes an issue when no preferred row
  is claimable. Inside each group the rows keep the order they had: the
  hive's priority tiers, and the worker's own walk inside a tier. A row the
  worker's own instance still holds stays first whatever its source.

For example, a farm that only finishes pull requests sets
`HIVE_REVIEWER_FARM_SOURCES=rework_author_owned,fix_ci,fix_review,fix_conflict`, and a
farm that takes pull requests before issues but still takes issues sets
`HIVE_REVIEWER_FARM_PREFER_SOURCES=rework_author_owned,fix_ci,fix_review,fix_conflict`.

The lists are read the way `bin/scanner-worker.sh` reads
`HIVE_SCANNER_REST_SOURCES` (below): split on commas, each entry trimmed,
matched exactly, `*` for every source. Two things differ. An empty farm
allowlist means every source, where the scanner worker's default is the
lane-only list whenever its agent turn runs behind no boundary (a custom
launch command, a host the sandbox cannot run on, the operator's opt-out —
see [Run a scanner worker](#run-a-scanner-worker)); confined, in the
contributor container or brokered, it is every source too. And a LISTED
scanner-worker allowlist
never takes a row with no `source`, where the farm counts
such a row as its role's default source: `review_queue` for the reviewer role
(a row in the review-queue shape carries none) and `issue_lane` for any other
role, so a farm limited to pull request sources never takes an untagged row.
A value the farm does not know is accepted, so a source a newer hive adds can
be named in advance; each worker names it once in its log when it starts,
together with the settings in force, which is where a typo shows.

## The farm's repository coverage

Which repositories a farm may work is not a farm-side decision
(hivecommons/hive#28769). Every cycle, after the gate, each worker asks the
hive the same question the producer entry point asks,

```text
GET /api/contribute/role-repos?role=<role>
```

and resolves its repository filter from the answer: every repository the hive
manages for the role, minus those a pause holds back entirely (a paused
repository's rows are skipped), while the write-restricting settings
(`open_prs:off`, `open_prs:workflow_only`, `auto_merge:off`) only name their
repositories in the log — they hold back writes, not the review and fix work
a farm turn is for. A repository added to the hive is therefore covered on
the next poll with no farm-side change.

`HIVE_REVIEWER_FARM_REPOS` may only NARROW that answer, and the narrowing is
named in the worker's log — reported, not silently honoured. Narrowing is
kept (rather than ignored the way the producer entry point ignores its
worker-side list) because a brokered farm's list is the read boundary the
credential broker enforces: a claim for a repository the broker does not list
is a permanent 403, so the hive's list cannot replace it. When the hive
cannot be reached, or is too old to serve the route, the worker-side list is
the whole filter and the log says so; with none set, every repository in the
queue is allowed, as before. An answer that serves no repository at all is
authoritative — the hive may manage nothing for the role or have paused
everything — so no row is taken and the fallback does not override it.

`bin/scanner-worker.sh`, the lane worker a farm hands a non-review lane to
and the drainer workers run directly, resolves the same route the same way
for its own `HIVE_SCANNER_REPOS` filter, so producers, drainers and checkers
read one source.

Configuration is sourced from `$HIVE_REVIEWER_FARM_CONFIG` (default
`~/.config/hive/reviewer-farm.env`) and then the environment, later wins:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_URL` | `http://127.0.0.1:8080` | hive base URL |
| `HIVE_REVIEWER_TOKEN` | unset | GitHub token used for the gate and queue reads |
| `HIVE_REVIEWER_TOKEN_FILE` | `~/.config/hive/reviewer-token` | file holding that token |
| `HIVE_REVIEW_TURN_TOKEN_FILE` | unset (a read-only broker is used) | file holding a read-only GitHub token of the same login, for the reviewer agent ([below](#what-a-reviewer-turn-can-do-on-github)) |
| `HIVE_REVIEWER_FARM_WORKERS` | `5` | number of workers |
| `HIVE_REVIEWER_FARM_ROLE` | `reviewer` | which lane the workers work: `reviewer` (reviewer role-work lane) or `scanner` (scanner role-work lane). A role whose lane is `adjudication_queue` or `ci_queue` is handed to `scanner-worker.sh` ([Run an adjudicator](#run-an-adjudicator), [Point Clankers at CI work](#point-clankers-at-ci-work)). Checked at the gate, picks the policy and the queue, and is embedded by `start` in every worker it spawns |
| `HIVE_REVIEWER_FARM_REPOS` | empty | optional comma-separated `owner/name` (or `owner/*`) allowlist. The farm's repository coverage itself comes from the hive (see "The farm's repository coverage" below): this list may only narrow the hive's managed repositories, and the narrowing is named in the worker's log; it is the whole filter only while the hive cannot be reached (or is too old to serve the route) |
| `HIVE_REVIEWER_FARM_SOURCES` | empty | optional comma-separated allowlist of lane `source` values; only rows whose source is listed are taken. Empty or `*` means every source |
| `HIVE_REVIEWER_FARM_SOURCES_EXCLUDE` | empty | optional comma-separated denylist of lane `source` values; it wins over the allowlist |
| `HIVE_REVIEWER_FARM_PREFER_SOURCES` | empty | optional comma-separated lane `source` values in priority order; their rows are tried first and nothing is dropped |
| `HIVE_REVIEWER_FARM_QUEUE_LIMIT` | `200` | lane rows read per cycle; a value above the hive's 200-row page cap, below 1, or not a number is clamped to 200 |
| `HIVE_REVIEWER_FARM_STATE` | `~/.local/state/hive/reviewer-farm` | state directory |
| `HIVE_REVIEWER_FARM_SWEEP_DIR` | empty | directory, for example `/tmp`, cleared of leftover git checkouts after each turn; for a container with ONE worker and nothing else that keeps a checkout there ([above](#run-a-reviewer-farm)) |
| `HIVE_REVIEWER_FARM_POLL_SEC` | `60` | idle poll interval: the wait after a pass that took nothing, or whose turn failed or was not delivered. A worker that just delivered a review reads the lane again at once and takes the next unclaimed head |
| `HIVE_REVIEWER_FARM_CLAIM_TTL` | `1800` | local claim expiry in seconds |
| `HIVE_REVIEWER_FARM_INSTANCE_HOST` | `$HOSTNAME` / `hostname` | machine name folded into the hub claim's instance id; worker ids repeat across machines, so this is what makes one worker's hub claim unique across the fleet |
| `HIVE_REVIEWER_FARM_AGENT_CMD` | `agent-launch.sh --exec claude -p` | executable that receives the prompt as `$1` |
| `HIVE_REVIEW_MODEL` | `ANTHROPIC_MODEL`, when certain | model name recorded with each review and shown in the public comment, for example `claude-sonnet-5.5`; it does not choose the model. Set it to `unknown` to keep the name private. Unset, the default `claude` launch uses `ANTHROPIC_MODEL` when that is a full model id (not an alias such as `opus`) and sub-agents are not set to another model; a custom agent command or another binary records unknown, so set it there ([#29378](https://github.com/hivecommons/hive/issues/29378)) |
| `HIVE_REVIEWER_FARM_CLAIM_RETRY_SEC` | `10` | first wait after a hub claim that could not be confirmed; doubles per consecutive failure |
| `HIVE_REVIEWER_FARM_CLAIM_RETRY_MAX_SEC` | `120` | longest claim retry wait before jitter |
| `HIVE_REVIEWER_FARM_CLAIM_RETRY_JITTER_SEC` | `10` | random 0..N seconds added to every claim retry wait |
| `HIVE_REVIEWER_FARM_START_JITTER_SEC` | `15` | random 0..N seconds a worker waits before its first poll |
| `HIVE_LANE_CLAIM_SPREAD` | `1` | `0` walks the lane exactly as the hive listed it instead of in the worker's own order inside each priority tier; shared with `bin/scanner-worker.sh` |
| `HIVE_LANE_CLAIM_PASS_TRIES` | `3` | unconfirmed hub claims (unreachable, 5xx) one pass may spend on different rows before the worker backs off and reads the lane again; at least 1; shared with `bin/scanner-worker.sh` |
| `HIVE_REVIEWER_FARM_LOCAL_CLAIM_FALLBACK` | `0` | `1` lets a REVIEWER turn run on the local claim alone when the hub claim cannot be confirmed; single-machine farms only, and the reviewer role only - the scanner role always fails closed (see above) |
| `HIVE_REVIEWER_FARM_PRESENCE_SEC` | `30` | presence heartbeat interval, at least 5 |
| `HIVE_REVIEWER_FARM_PRESENCE_MISSED_BEATS` | `3` | missed heartbeats before the hive drops the row; the lifetime sent is this times the interval (90 seconds) |
| `HIVE_REVIEWER_FARM_PRESENCE_TTL` | unset | explicit presence lifetime in seconds, overriding the product above |
| `HIVE_REVIEWER_FARM_SIGNOFF_TIMEOUT_SEC` | `10` | bound on a stopping worker's claim release and presence sign-off together |
| `HIVE_REVIEWER_FARM_AGENT_STOP_GRACE_SEC` | `3` | how long a stopping worker's agent turn gets to exit before it is killed |

The local claim is renewed at a third of its TTL while a reviewer turn runs,
never faster than every 30 seconds, so a long turn is not pruned and claimed
by another worker. The hub claim is renewed at a third of the lifetime the
hive granted (the claim answer carries the live `claim_ttl_s`), which can be
far shorter than the local TTL.

The token is sent to `curl` through a config on stdin, never on the command
line, and is removed from the lane agent process's environment — both token
names (`HIVE_REVIEWER_TOKEN` and, on a machine that also runs
`bin/scanner-worker.sh`, `HIVE_SCANNER_TOKEN`) are stripped before the agent
command runs.

### What a reviewer turn can do on GitHub

A reviewer reads a pull request whose author controls its text, and writes
nothing to GitHub: the verdict goes to the hive. So the farm gives a reviewer
agent no credential that can write
([#27876](https://github.com/hivecommons/hive/issues/27876)): not the machine's
or pod's GitHub login, and not the path of the worker's token file. The turn
gets its own `gh` config and token cache, no `GH_TOKEN`, `GITHUB_TOKEN`,
`HIVE_GITHUB_TOKEN`, `GITHUB_PAT` or enterprise token variables, SSH agent or
askpass program, and no `git` credential helper, auth header, cookie file or
token-carrying `insteadOf` rule from git config. Scanner turns push, so they
keep the login. A worker of the
[brokered deployment](clanker-isolation.md#the-brokered-reviewer-worker) holds
no credential to begin with.

- **Default: a read-only broker.** Nothing to set up. For each turn the worker
  runs `bin/clanker-broker.js` on loopback, for the repository under review
  only. It holds the worker's token and adds it to what its allowlist lets
  through: the hive's review routes, GitHub reads and `git` fetches. Verdicts
  are delivered as before, and a private repository can be read. Every request
  needs a key made for that turn, which stays in private files and out of every
  command line, and the broker ends with the turn. `gh` has no
  login; the prompt says what to use instead. The worker logs a warning at start
  that no read-only token is set. This mode needs `node`.
- **With `HIVE_REVIEW_TURN_TOKEN_FILE`.** The turn's `gh`, `git` and hive
  commands use that token, and no broker runs. Create a fine-grained token with
  read access only, signed in as the same login (the hive matches a verdict to
  its reviewer by login). If the worker's own `reviewer-token` is read-only, name
  that file. GitHub reports what every token but a fine-grained one may do: a
  token that can write is refused, and so is one GitHub gives no answer about.
  For a fine-grained token (`github_pat_...`) the worker takes your word, and
  logs that it did.

The reviewer worker, and `start`, refuse with exit code 78 and the reason before
any pull request is claimed when a turn could not run:

- the token file is missing, unreadable or empty, can write, or is not a
  fine-grained token and GitHub did not say what it may do;
- no read-only token is set and the broker cannot run: there is no `node`, or
  `HTTPS_PROXY` holds a user name and password, or it is set and `node` is older
  than 22.21 (or 24.5 in the 24 line);
- `git` is older than 2.32;
- Copilot cannot sign in (below).

They never fall back to the worker's own login. A lane-role worker is not asked
for any of this.

**Copilot.** Copilot can sign in to its model through `GITHUB_TOKEN`, `GH_TOKEN`
or `gh`'s stored login, and a reviewer turn has none of them. Do one of these on
the worker:

- set `COPILOT_GITHUB_TOKEN` to a fine-grained token whose only permission is
  *Copilot Requests* (the turn keeps this variable, and the agent's own shell
  commands do not see it); or
- run `copilot login` once as the user the worker runs as.

A token file at `/data/copilot-token-pat` works as well. A Copilot worker with
neither that file nor `COPILOT_GITHUB_TOKEN` asks Copilot one short question at
start, in the environment a turn gets, and refuses to start when it cannot sign
in. With a stored login that costs one request per worker start.

This takes the login away from what the agent's `gh` and `git` pick up from the
environment and git config; it is not a sandbox. `git` still reads `~/.netrc`
by itself, a proxy URL with credentials in git config is kept, and a process of
the same user can go looking for a token file or an SSH key. So make the farm's
own token read-only as well, or use the brokered deployment.

## One pull request, one fixer

Pull request fix work reaches a scanner through two channels that keep
separate books: this REST lane (the claim ledger) and the websocket fix queue
a relay is dispatched from. Before
[#25978](https://github.com/hivecommons/hive/issues/25978) neither read the
other, so a farm worker could claim a PR through the lane while a relay was
dispatched the same PR from the fix queue, and both pushed to one head
(measured: two PRs double-held while 17 of 20 relay instances sat idle). The
hub now checks each channel against the other's live state at the moment it
decides, not against the Activity Monitor's cached payload:

- **A lane claim is refused while a relay is fixing the PR.** The claim
  answers `409` `held` in the usual shape: `held_by` names the relay
  (`login#connection` when a connection records the task, the bare login
  otherwise), `expires_at` is the dispatch's lease expiry (or the end of the
  acceptance window, `hub.rework_accept_window_s`, for a dispatch not leased
  yet), and `reason` says it is the fix queue. A `rework_author_owned` row the
  listing still offers carries the same relay in `claimed_by` /
  `claim_expires_at`, so a worker skips it without attempting the claim.
- **A lane claim of a fix-queue row carries the queue's own dispatch
  restrictions.** The issue lane lists the fix queue's own rows
  (`fix_ci`/`fix_review` with no stage) beside the board's, and the claim
  re-reads, for the claiming worker's login alone, the rules the relay
  dispatch applies to the same row: a row bound to its author by a recorded
  direction is withheld (`author_direction`) and admitted only to the
  author's own claim — unless a fixer already reported nothing to push on
  its head, which the relay dispatch refuses the author too; a row the login
  is push-held from, or one it cannot
  push with its own credential, is refused — the claim lends no key, so a
  REST claim is always an own-login push or nothing, while a relay may still
  be lent a key under `hub.contribute_fix_lent_push`. The worker's prompt
  carries the matching push path for these rows: work on the existing pull
  request's own head branch, open no second pull request, never rewrite the
  author's commits, and report `not_writable` when this identity cannot push
  the branch. With `decisions.worker_verdict: evaluate`, a fix-queue row the
  one verdict gives to another worker or to nobody is withheld as
  `worker_verdict` and refused to every claim, the same rule the relay
  dispatch applies; it stays queued until a later board build's verdict
  agrees ([The fix queue](one-decision-rule.md#the-fix-queue)).
- **The fix queue does not dispatch a PR a lane worker is fixing.** The PR
  stays queued, the relay is handed the next queued fix it can take (or
  ordinary work when there is none), and the hub logs `fix queue: skipped a PR
  a lane worker is fixing` with the holder at debug level. It is dispatchable
  again as soon as the lane claim is released or lapses.
- **The hive's resident fixer yields, and is yielded to.** See
  [The resident fixer joins the rule](#the-resident-fixer-joins-the-rule).
- **Fixing lanes exclude each other on a pull request.** Claims are keyed per
  role, so two roles could each hold the same PR (a `ci-maintainer` on the CI
  queue and a `scanner` on the issue lane). The second role's claim is now
  `held`, naming the first. Two roles' lanes claiming one *issue* behave as before; a relay working the
  issue does refuse the claim ([One issue, one worker](#one-issue-one-worker)).
- **A review is not a fix.** A claim taken from the review queue never blocks
  a fix and is never blocked by one: a reviewer reads the head, it does not
  push to it.

Live means what each side already means by it. A lane claim is live while it
is unexpired; a worker that died stops renewing and stops blocking the fix
queue when `claim_ttl_s` runs out. A fix dispatch is live while its lease is
live (or it is still inside the acceptance window) and its holder has a relay
heartbeat inside the presence window; a dispatch whose lease expired or was
released, that nobody leased in time, or whose holder has no relay left does
not refuse a lane claim. Neither side can be blocked forever by a holder that
is gone.

A claim and a dispatch of the same PR at the same instant cannot both be
granted: the lane's check-and-claim and the fix queue's check-and-book run
under one lock inside the hub. That lock is per hub process. The claim ledger
is shared by every process that mounts the contributors data directory, so a
second process's lane claim is still seen by the fix queue on its next
dispatch pass, but the fix queue itself lives in one process's memory.

### One answer for every caller

Each hand-out, claim and kick above began with its own check, and each check
reads some of the places a fixer leaves a trace, not all of them. A relay that
still works a pull request after it left stage 072 is known to the relay
hand-out and to nobody else, for example. One shared answer now reads them all
([#28120](https://github.com/hivecommons/hive/issues/28120)):

| Source | Who holds the pull request | Until |
|---|---|---|
| `fix_queue` | a relay with a task from the fix queue | its lease, or the acceptance window, ends, or the relay goes quiet |
| `relay_task` | a connected relay whose task the queue already dropped | it reports, goes quiet, or one hour after the hand-out |
| `draft_issue` | a relay working the issue a draft covers | that task ends |
| `resident_fixer` | the hive's own fixer | its turn ends, or `review.pending_fix_ttl` |
| `lane_claim` | a fixing claim on the role-work lane | the claim lapses |
| `earlier_hub_task` | a relay handed the task before the hive restarted | five minutes after the restart |
| `booked_handout` | a hand-out booked moments ago; only the hive's own fixer waits for it | `contribute.rework_requeue_interval` |

`contribute.fixer_authority` says which answer counts. In `shadow`, the
default, every caller keeps its own check. In `enforce` the shared answer
decides, and a refusal looks the same as before: `held`, the holder and the
expiry. In both modes a difference is logged as `one fixer: whoIsFixing and the
caller disagree` and counted, at most once in ten minutes for one pull request
and caller, in `fixerAuthority` on `/api/status` and in
`hive_fixer_authority_disagreements_total{caller,answer,source}` on `/metrics`.
`answer` is `authority_held` when the shared answer names a holder the caller
did not see, and `caller_held` the other way round.

## One issue, one worker

An issue reaches a worker in two ways that also kept separate books: a farm
worker claims it on this REST lane, and a websocket relay is handed it by task
selection. Before
[#26157](https://github.com/hivecommons/hive/issues/26157) neither read the
other: the lane claim checked only that the issue was in the role's lane, and
selection never read the lane's claim ledger. Measured on 2026-12-22, four
issues were each worked twice within 10 to 20 minutes, by a relay and by a
second session of the same login, and three of them ended with two open pull
requests. The hub now checks each way against the other's live state at the
moment it decides. The login is never consulted: a farm worker and a relay
under one login are two workers.

- **A lane claim makes task selection skip the issue.** While a lane claim on
  an issue is live, no relay is handed that issue, including a relay of the
  claim holder's own login. Selection moves on to the next issue in order and
  counts the skipped one as `in_flight` in `task_unavailable.filtered`; the
  hub logs `skip: issue is held` with `lane claim held by <login#instance>
  (<role> lane)`. The Ready-work queue withholds the issue as in flight with
  the same holder. A standby dispatch is refused the same way.
- **A relay's task makes a lane claim `held`.** A claim on an issue a relay is
  working answers `409` `held`: `held_by` names the relay (`login#session`, or
  `login#connection` for a relay with no session label), `expires_at` is when
  the task's lease lapses unless the relay renews it, and `reason` says the
  relay is working it from task selection.
- **A claim is decided by the listing's own admission.** A claim on an issue
  runs the admission ladder the lane listing uses, at claim time and on the
  hive's current state rather than the listing's snapshot. An issue the listing
  would show as withheld (an open pull request covers it, a tracker, an
  umbrella or owner-only issue, a cooldown, an operator hold, a relay's
  resumable lease, a repository-level refusal) is refused `409` `not_in_lane`
  with `withheld_reason` and the listing's own `withheld` row, so a worker
  cannot claim what its listing would not offer. The worker that already holds
  the item is renewing and is never judged: the open pull request that covers
  the issue by then is its own.
- **Cover is read from the forge at the claim.** After the ladder admits the
  issue the hub asks GitHub whether an open pull request already closes it
  (the dispatch gate a relay's assignment already runs). A refusal answers
  `not_in_lane` with `withheld_reason: open_pr_linked` (or `live_gate` for a
  hold or a lost triage label) and is remembered for two minutes, during which
  the listing withholds the issue as `live_gate` and the read is not repeated.
  A failed read does not refuse the claim: the ladder has already judged the
  issue, and the worker checks cover once more before it opens a pull request
  (below).
- **An unfinished hive draft refuses the claim.** When the claim ledger records
  an open draft or do-not-merge pull request for the issue, the hub then applies
  the relay hand-out's unfinished-draft rule. A draft another worker is
  finishing, an ended hive task's unfinished draft, a contributor fork's draft
  the hive may still take over, or a pull request that cannot be read answers
  `not_in_lane` with `withheld_reason: live_gate`. A lane claim carries no
  instruction to finish a draft; that is a relay's task. A repository on
  another forge has no draft to read. The listing does not apply this rule and
  the refusal is not remembered.
- **The listing names the holder either way.** A row for an issue a relay is
  working carries that relay in `claimed_by`: on the `withheld` row the ladder
  lists it under (`in_flight`), and, with `claim_expires_at`, on an `items` row
  the shared snapshot still offers because the relay took the issue after the
  snapshot was built.

Live means what each side already means by it. A lane claim is live while it
is unexpired; a worker that died stops renewing and stops blocking selection
when `claim_ttl_s` runs out. A relay holds an issue while one of its
connections carries it as its current task. A relay that disconnected is no
longer a holder, but the issue stays `in_flight` in the listing (and so is not
claimable) for as long as its resumable lease lives; once the lease is gone
the issue is claimable again.

A lane claim and a selection of the same issue at the same instant cannot both
be granted: the lane's check-and-claim and selection's commit of the relay's
task run under the lock the one-fixer rule uses. If a lane worker claims the
issue between selection's scan and its commit, the lane worker keeps it,
nothing is committed for the relay, and the same `ready` scans again and hands
out the next issue.

Two different roles' lanes claiming one issue behave as before: claims are
keyed per role, and this rule is about the lane against the relay.

**Before the pull request is opened.** A second pull request can still appear
while a worker's turn is running. Both worker paths (except a brokered
scanner worker, below) check again immediately before `gh pr create`: they
ask GitHub for the open pull requests that close the issue
(`closedByPullRequestsReferences`, so a pull request in another
repository that says `Fixes owner/repo#N` counts), and refuse the create when
there is one.

- A scanner worker (`bin/scanner-worker.sh`) runs its agent with a `gh` that
  makes the check (`bin/hive-pr-cover-gh.sh`). A refused create ends the turn
  with the outcome `covered`: the claim is released with `outcome: covered`
  and a `reason` naming the covering pull request, whatever the agent exited
  with, and the worker log says `stopped <repo>#<n> before opening a duplicate
  pull request`. `HIVE_SCANNER_PR_COVER_CHECK=0` switches it off. A brokered
  scanner worker (`HIVE_CLANKER_BROKER_URL` set) skips this check: `gh` has no
  login there and the query is GraphQL, which the broker refuses, so the
  hive's claim is its only guard against a duplicate; see
  [ClankeR isolation](clanker-isolation.md#limits-specific-to-the-scanner).
- A relay's agent gets the same refusal from the `gh` wrapper
  (`reason=issue_covered_by_open_pr`), for the issue in its task file. The
  refusal tells the agent to stop and print `HIVE_VERDICT: no_work_needed`
  naming the covering pull request, which is the outcome the relay reports.
  `HIVE_PR_COVER_CHECK=off` in the agent's environment switches it off.
  Before that check the wrapper also asks the hive whether the worker's claim
  is still live (`pr_open_claim_refused`); see the pull-request open ask in
  [contributor-relay.md](contributor-relay.md).

The check applies to a pull request into the issue's own repository. A pull
request into another repository is not judged (it cannot be told from one
change that spans two repositories), an open pull request from the turn's own
head branch is left to `gh`, and a forge that cannot be read does not block
the create. A draft the hive named when it granted the claim is not a cover
either: when the issue was taken back from its idle holder, the turn starts
from that draft, so the scanner worker's wrapper skips it
(`HIVE_PR_COVER_RELEASED`, the draft numbers, comma separated) and the relay's
wrapper skips the drafts in the task's `released_drafts`. Only an open draft in
the issue's own repository that the hive named counts; any other pull request
still refuses the create.

Should two pull requests for one issue be opened anyway, the duplicate-fix
sweep still resolves them: it keeps the most ready pull request — merge
labels, a trusted approving head review, green checks, a green mergeable
fresh head, then age, with the more complete diff only breaking a tie
between same-aged pull requests (the raw diff size is padderable, so it
never overrides age)
([#26367](https://github.com/hivecommons/hive/issues/26367)); the same fix
on two different base branches is the release process, not a duplicate —
and closes the other hive-authored ones on the line or comments on ones a
person or relay contributor opened — unless the losing PR also closes an
issue the keeper does not,
in which case it is left untouched so that issue keeps its only fix
([#26308](https://github.com/hivecommons/hive/issues/26308)). It works per
repository, so a pair split across two repositories is not resolved by it.

### The resident fixer joins the rule

The fix kick the review dispatcher plans for `review.fixer_agent` is a third
channel that pushes to PR branches, and since
[#26253](https://github.com/hivecommons/hive/issues/26253) scanner workers are
offered the PRs it used to have to itself. One pull request has one worker
across the hive's agents, relays and lane workers:

- **The fixer yields to a worker.** A PR a lane worker claimed or a relay is
  fixing gets no fix kick: the cycle logs the exclusion
  `held-by-lane-worker-or-relay` naming the holder, spends no attempt, records
  no hold, and plans the fix again once the holder lets go. The repair queues
  that list red and conflicting PRs for the hive's agents (the FIX-BEFORE-NEW
  block, the shared CI queue, the PR list) mark the same PR `busy` and
  suggest-only while a worker holds it, the hive's own PRs included.
- **A worker is not offered a PR the fixer is working.** "Working" is a fix
  kick that was delivered for the PR's **current head** less than
  `review.pending_fix_ttl` (2h) ago. Such a PR is withheld on the lane
  (`in_flight`, "the hive's resident fixer is working this head"), a claim on
  it is refused naming the fixer agent, it is not dispatched to a relay, and a
  relay's idle answer counts it under `rework_resident_fixer`. A kick for an
  older head, or one past its window, holds nothing: the dispatch state keeps
  a PR's rows for as long as the PR is open, and reading every one of them as
  a hold would keep most of the hive's rework from the workers for good. A kick
  that was planned but deferred because the fixer's session is busy holds
  nothing either.
- **Lapse returns the PR to both.** A lane claim that expires or is released,
  a relay's dispatch whose lease ends, and a fix kick past its window each stop
  holding at once. Nothing has to be cleared by hand.
- **Restart.** Every side is read from a store that outlives the process: lane
  claims from the claim ledger, the fixer's kicks from
  `review-dispatch-state.json`, and a relay's hand-out from the PR's stage
  record. A relay's dispatch itself is in memory, so since
  [#27757](https://github.com/hivecommons/hive/issues/27757) each running fix
  task is also written to its own file in `fix-tasks/` beside
  `task-leases.json`, and for five minutes after the restart — while the old
  hub of a rolling update may still be handing out tasks — the new hub reads
  those files: a relay that reports on a task the hub never booked gets it
  back, a PR in a recorded task is neither handed to another relay nor
  requeued, and the relay the record names (its login and session label) is
  offered its own PR when it asks for work. Past that window an unclaimed
  record holds nothing, and its file is swept within the hour. The fixer also
  leaves alone a PR whose hand-out was booked less than
  `contribute.rework_requeue_interval` (15m) ago, until the relay reconnects
  and takes its task back.
- **The kick decides, not the plan.** A fix is planned early in the eval cycle
  and its kick goes out later, so the plan's look at who holds the PR can be
  out of date. Right before the send the hive asks again and records the
  fixer's hold in one step, under the same lock a lane claim and a relay
  dispatch are decided under. Whichever comes second is refused: a PR a worker
  took since the plan gets no kick (`review fix kick not sent` in the log,
  planned again next cycle), and a claim made while a kick is being sent is
  answered `held` by the fixer.
- **When the fixer's hold ends.** The hold lasts as long as the kicked turn,
  also after the fixer has pushed a new head. It ends when the send fails, when
  the runtime reports the turn over (even with nothing pushed), or at
  `review.pending_fix_ttl`.
- **What this does not cover.** The repair queues give an agent a list of red
  PRs, not one PR, and record no hold. Such a list says `busy` for a PR a
  worker holds when the list is written; a worker that claims a listed PR
  afterwards is not known to that agent. A push that loses such a race is
  refused by git as a non-fast-forward, and the worker prompt says to add
  commits and not to force-push.

## Run a scanner worker

A scanner that is connected only over the relay websocket never sees
author-owned rework at `stage/072-returned-to-contributor`: `selectFixTask`
serves the fix queue, not that rework. `bin/scanner-worker.sh` is the REST
consumer for it. It re-checks `role-trust?role=scanner` every cycle, reads
`GET /api/contribute/role-work?role=scanner`, claims the first item through
`POST /api/contribute/role-work/claim` with this worker's instance, renews at
a third of the granted `claim_ttl_s` while the turn runs, and releases with
`completed`, `failed` or `abandoned` on every exit path — including a `stop`
during a turn and a turn that ends without pushing.

```bash
bin/scanner-worker.sh gate
bin/scanner-worker.sh start
bin/scanner-worker.sh status
bin/scanner-worker.sh stop
```

The lane carries the same sources the websocket relay serves
(`issue_lane`, `fix_ci`, `fix_review`) as well as the lane-only ones: rework
(`rework_author_owned`), the board's stage-070 fixing rows
(`fix_review`/`fix_conflict`/`fix_ci`) and the scanner's stale-claim
takeovers (`stale_claim`); the fixing and stale-claim rows are never served
by `selectTask`/`selectFixTask`. The worker's REST poll defaults to every
source wherever its agent turn is confined, and drops `issue_lane` wherever
it is not (for the scanner, to the lane-only list
`rework_author_owned,fix_review,fix_conflict,fix_ci,stale_claim`):

- **Confined, the default on a host**: the worker's own default launch (no
  `HIVE_SCANNER_AGENT_CMD`, the claude binary) runs every turn with the same
  posture `just contribute-hive claude local` gives the relay — Claude
  Code's native OS sandbox, filesystem writes confined to
  `HIVE_WORKSPACE_DIR` (default `~/workspace`), the worker's agent cwd, the
  build cache and the worker's state directory, host-state commands denied,
  `dontAsk` permissions. The preflight is the relay's too: on Linux,
  bubblewrap and socat must be installed and a sandboxed no-op must run, or
  the worker logs why it is not confining and falls back to the lane-only
  default rather than start turns that would fail. Opt out with
  `HIVE_SCANNER_AGENT_SANDBOX=0`, or the relay local mode's own escape hatch
  `HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX=1`.
- **Confined by the deployment**: inside the contributor container and in
  broker mode ([clanker-isolation.md](clanker-isolation.md)) the container
  or the broker is the boundary, the sandbox flags stay off, and the default
  is every source (the k8s template pins it, because a pod runs no relay —
  one pool is then the whole scanner fleet).
- **Not confined**: a custom `HIVE_SCANNER_AGENT_CMD`, another agent binary,
  a host the sandbox cannot run on, or the opt-out above. The default drops
  `issue_lane` — for the scanner the lane-only list, for any other role that
  may sit on an issue lane every source except `issue_lane` — so issue work stays on a relay pool beside the worker,
  the same fail-closed rule that makes the local launcher start the scanner
  as a relay wherever this worker cannot confine the turn (the launcher's
  `serves-issues` preflight answered for its own environment; the worker
  resolves confinement again when it starts, and the two can disagree).
  `HIVE_SCANNER_REST_SOURCES` widens the poll by hand: `*` is every source,
  and an unconfined worker pinned to it says so once in its log.

The hub's one-issue and one-fixer rules, not a client-side allowlist, are
what keep a relay and a worker off the same item, so a widened pool costs a
relay a pass-over, never double work.

**Which repositories the worker may work comes from the hive**
(hivecommons/hive#28769). Every cycle, after the gate, the worker asks
`GET /api/contribute/role-repos?role=<role>` — the same route the producer
entry point and the reviewer farm read — and resolves its `HIVE_SCANNER_REPOS`
filter from the answer: every repository the hive manages for the role, minus
those a pause holds back entirely (a paused repository's rows are skipped),
while the write-restricting settings only name their repositories in the log.
A repository added to the hive is covered on the next poll with no
worker-side change. `HIVE_SCANNER_REPOS` may only NARROW that answer, and the
narrowing is named in the log — reported, not silently honoured — because a
brokered worker's list is the read boundary the credential broker enforces.
When the hive cannot be reached (or is too old to serve the route) the
worker-side list is the whole filter and the log says so; with none set, every
repository in the lane is allowed, as before. An answer that serves no
repository at all is authoritative — no lane item outside the cadence turn
item is taken — because the hive may have paused everything. The cadence
lane's turn item is exempt from the filter, as it always was: the produce
adapter resolves its own list for the turn and fails the turn on an empty
answer.

**A worker lent for reviews runs its review turns read-only**
([#28282](https://github.com/hivecommons/hive/issues/28282)). A lane worker
whose role's lane is `review_queue` (a reviewer-role agent started on
`bin/scanner-worker.sh`, or a hand-pinned `HIVE_SCANNER_REST_SOURCES` that
names the source) takes reviewer-lane rows, and such a turn reads a pull
request whose author controls its text. It gets the same environment a
reviewer farm turn gets, from the same library
([What a reviewer turn can do on GitHub](#what-a-reviewer-turn-can-do-on-github)):
the operator's read-only token (`HIVE_REVIEW_TURN_TOKEN_FILE`), or a
read-only broker the worker runs for the length of the turn — never the
worker's own GitHub login and never its token's path, so a pull request that
misleads the turn cannot push, comment or label with it. The turn is given
the reviewer's prompt, not the worker's fix prompt: it reads the reviewer
policy (`reviewer-queue.md` from the policy directory, or `HIVE_SCANNER_REVIEW_POLICY`)
and delivers its verdict through `hive-review-verdict.sh`, which reads the
read-only token or the broker's key from the environment the turn was given.
A lent review worker needs what a reviewer farm needs (node and git 2.32 or
newer, see [Run a reviewer farm](#run-a-reviewer-farm)). Before the first review
row is claimed, the worker refuses (exit 78) when a review turn could not
start here, exactly as the farm does at start. Fix turns (every other source)
keep the login, because they push.

A board row carries its `stage` slug; a `fix_ci`/`fix_review` row with no
`stage` is the fix queue's own, which the websocket serves and the lane's
claim admits under the fix queue's own dispatch restrictions, applied to the
claiming worker's login
([One pull request, one fixer](#one-pull-request-one-fixer)), so a listed
allowlist leaves it alone and only `*` takes it.

**An idle relay is handed the rework rows too**
([#26249](https://github.com/hivecommons/hive/issues/26249)). The
`rework_author_owned` rows are the returned PRs that are not in the fix queue,
so a relay, which is handed only actionable issues and fix-queue items, never
saw them: 14 of 22 connected scanner relays sat idle on `no_matching_work`
while the lane listed 53 unclaimed rows. With `contribute.relay_lane_rework`
on (the default), a relay that holds an issue-lane role and finds neither a
queued fix nor an admissible issue is offered its lane's rework rows, in the
lane's order. A row it may take is put in the fix queue and handed out as an
ordinary `fix-pr` task at that `ready`. What decides:

- **One PR, one worker.** The booking re-reads the lane's claims under the
  same lock a lane claim takes, so a row a farm worker claimed is skipped and a
  row a relay was handed answers a lane claim `held`
  (see [A PR a lane worker is fixing is not dispatched](contributor-relay.md)).
- **What is offered.** The lane's own verdict, asked again at hand-out time:
  this hive's owners' PRs only, a head the hive can push, not held, not
  settling after a push, not judged to need no work.
- **Who may take it.** A relay whose contributor can push the PR's branch with
  their own login (the branch is in the repository and the login has write, or
  a fork that allows maintainer edits), or one the hive lends a push key under
  `hub.contribute_fix_lent_push`. The relay needs the role (and, for a Clanker,
  the grant) and the repository inside its acknowledged scope. No other
  credential is involved.
- **Whose rework it is.** With `contribute.rework_takeover` on (the default)
  the PR's author keeps no monopoly: another contributor's relay takes the
  rework over, adds its own signed-off commits on top of the author's (the
  `fix-pr` prompt says not to squash or re-author them), and the board's
  `rework.actor` and the row's holder name that contributor. The author's own
  relays get first refusal for `contribute.rework_author_first_window` (10m)
  from the moment the PR was returned, and only while one of them is online.
  One kind of rework never changes hands: a PR whose failing check is
  "Sign-off survives the squash" or "ai-credit / No AI credit lines in
  commits" needs its commit messages rewritten, so it
  goes only to its author's relay or, when the hive's App opened it, to the
  contributors `contribute.hive_pr_rewrite_logins` names ([#28004](https://github.com/hivecommons/hive/issues/28004)).
- **Pacing.** One head is handed out at most once per
  `contribute.rework_requeue_interval` (15m) and at most
  `contribute.relay_rework_max_handouts` (6) times in all, counted on the
  PR's stage record together with lost-delivery requeues.

A relay that is still handed nothing is told why: the `filtered` counts of its
`task_unavailable` answer carry `rework_claimed`, `rework_cannot_push`,
`rework_author_first`, `rework_other_author`, `rework_cooldown`,
`rework_resident_fixer`, `rework_handouts_spent`, `rework_operator_hold`, `rework_repo_out_of_scope`,
`rework_disabled_repo`, `rework_no_stage_record`, `rework_no_longer_offered`,
`rework_not_checked_yet`, `rework_only_trust_gate` (the recorded reason waits
for a person to trust who is behind the pull request — its author, or for
`untrusted-merger` whoever queued its merge — and the head shows nothing to
fix) and `rework_queued_cannot_push` beside the issue
filters, and a queue with no issue but with filtered rework answers
`no_matching_work`, not `queue_empty`. The REST poll's default already
leaves the relay's sources to the relay wherever the worker's turn runs
unconfined (see above); a widened `HIVE_SCANNER_REST_SOURCES` is what takes
them from it.
`bin/reviewer-farm.sh` reads its own source lists the same way
(`HIVE_REVIEWER_FARM_SOURCES`, `HIVE_REVIEWER_FARM_SOURCES_EXCLUDE` and
`HIVE_REVIEWER_FARM_PREFER_SOURCES`, described with the reviewer farm above). The lane's own `withheld` rows are never in `items`, and an item
another live worker holds (`claimed_by`) is skipped and logged once; a claim
record whose `claim_expires_at` has passed, or one the worker's own instance
left behind, is claimed (the hub prunes the first and renews the second). The
expiry is read in the UTC `Z` form and the local-offset form alike, and a
record whose expiry cannot be read stays held.
Priority tiers are taken in the hive's order, and inside a tier each worker
walks in its own order (`HIVE_LANE_CLAIM_SPREAD`, see the reviewer farm
above). A claim the hub did not confirm starts no turn; the worker tries the
next candidate, and after `HIVE_LANE_CLAIM_PASS_TRIES` unconfirmed claims the
cycle ends and is retried on the next poll. The retired source split was a
courtesy, never the guard: the hub itself refuses a lane
claim on a PR a relay is fixing from the fix queue and never dispatches a PR
a lane worker holds
([One pull request, one fixer](#one-pull-request-one-fixer)), and it refuses a
lane claim on an issue a relay is working and never hands a relay an issue a
lane worker holds ([One issue, one worker](#one-issue-one-worker)). On an
issue the worker also re-checks cover right before the agent's `gh pr create`
and releases with `covered` instead of opening a duplicate.

**The hive's own pull requests are rework a scanner may take**
([#26253](https://github.com/hivecommons/hive/issues/26253)). Measured on a
live hive: 147 pull requests in rework, 111 of them opened by the hive itself,
68 conflicting or wearing `needs-rebase` (the oldest for more than 15 hours),
and about 15 scanner workers mostly idle. Nothing offered a hive-authored PR to
a scanner: the lane admitted this hive's owners' PRs at
`stage/072-returned-to-contributor` only, and the hive's one resident fixer
works one PR at a time. With `contribute.hive_authored_rework` on (the
default) the lane also lists a hive-authored PR at `stage/070-fixing` or
`stage/072-returned-to-contributor` as a `rework_author_owned` row with
`hive_authored: true`, and, in detailed mode, the hive's own draft that
nothing has moved for `hub.pr_wait_own_draft_idle` as one with
`finish_draft: true` (it carries no stage of its own; the simple workflow's
lane offers the same draft), so both hand-out paths carry it: a lane worker
claims it on the REST endpoint and an idle relay is handed it as a `fix-pr`
task. Who opened the PR does not decide who may rework it. Any contributor's
scanner that holds the role (and the grant, for a Clanker) may take it; neither
`contribute.rework_takeover` nor the author's first refusal applies to a
hive-authored row, since there is no author relay to keep it for.

- **What is a hive-authored row.** The row's author kind is `hive` and the
  login that opened it is one of the hive's posting identities (the App bot,
  `project.ai_author`) or one of this hive's owners. A label alone
  (`author/hive`, `agent/*`) never admits a PR, so a stranger's branch is never
  handed to a credentialed session.
- **What is offered.** A row with a defect a push repairs: the branch conflicts
  with its base or wears `needs-rebase`, a check on the current head is red, or
  a reviewer asked for changes on the current head — a request the row's
  reason recorded on a commit the PR has since replaced is not offered: the
  author pushed past it, so it waits on the reviewer to look again, not on a
  worker ([#26470](https://github.com/hivecommons/hive/issues/26470)). A row
  with none of these is not rework, with one exception: the hive's own draft,
  once nothing has moved it for `hub.pr_wait_own_draft_idle`, is offered with
  the finish-draft job in its title — finish it and mark it ready, or close it
  naming the merged pull request that already did its work
  ([#29304](https://github.com/hivecommons/hive/issues/29304)). It needs no
  defect, only the idle wait.
  Not offered at all: a fork the hive cannot push, a superseded PR, and a row
  that waits on a person or a dependency (`needs-human`, `needs-decision`,
  `blocked`). Every other draft — a person's, an owner's or a contributor's —
  stays with its author or the takeover clock; only the hive's own is offered.
- **A pushed head follows its CI.** The row's `push` stays `pushed` until the
  head changes, so it does not mean checks are running. While they run the row
  is withheld as in CI. Once they have all finished (Prow's `tide` status is a
  merge gate, not a check) the row is offered when the pushed head is red, has
  changes requested on it, or was returned to rework after the push; otherwise
  it is withheld as waiting for the hive's review
  ([#26558](https://github.com/hivecommons/hive/issues/26558)) — except the
  hive's own draft, which nobody reviews: its green head is not withheld for
  review but offered through the finish-draft exception above.
- **What is withheld, by name.** A row something else has in hand stays in the
  lane's `withheld` list as `in_flight` with the reason in `detail`: checks
  still running on the head, an operator hold, a rebase attempt a delivered
  kick handed to the hive's fixer (until its deadline; an attempt that is only
  queued behind the fixer's one session holds nothing), a maintainer's
  rebase-then-merge follow-through, a head
  the hive deferred to an open incident, and the resident fixer working the
  head. A head whose lane turns ended without a push is withheld as
  `no_progress` by the same bound an author-owned row follows
  ([#25999](https://github.com/hivecommons/hive/issues/25999)): the release
  answer reports the bound for this lane too, so its listing and claim
  refuse the head the answer says the lane stopped offering. A head whose
  last push the tracker row still shows as `pushed` is
  withheld as checks still running too, with one exception: when the PR
  conflicts with its base or wears `needs-rebase` the row is offered, because
  no CI run or re-review ends a conflict
  ([#26533](https://github.com/hivecommons/hive/issues/26533)).
- **One worker per pull request, the resident fixer included.** See
  [The resident fixer joins the rule](#the-resident-fixer-joins-the-rule).
- **The credential.** Nothing new is lent. A relay takes the row when its
  contributor can push the PR's branch with their own login, or when
  `hub.contribute_fix_lent_push` lends that one task a key (default `off`; this
  change does not touch it). A lane worker (`bin/scanner-worker.sh`) is lent
  nothing: it pushes with the git login of its own machine, so the claim is
  refused `not_in_lane` with `withheld_reason: rework_cannot_push` and the
  reason in words when that login cannot push the branch, and the caller's
  later listings move the row to `withheld` instead of offering it again. A
  relay that cannot push counts the row under `rework_cannot_push`.
- **Order.** The operator's pin, then [priority items](#priority-items-what-is-handed-out-first) (a counted star, an end-user issue,
  a high-priority label, an item a blocked item waits for), then age, with pull requests outside merge trains
  offered before train members (see the Merge trains bullet below). Inside
  one priority class, rework whose only problem is its base (a conflict or
  `needs-rebase`, no red check, no changes requested; `base_only: true` on
  the row) is offered after rework with a defect of its own, because the next
  sibling merge moves the base again and undoes the rebase.
  `contribute.rework_base_only_last: false` puts age back in charge.
- **Merge trains.** Only the front of a train should get a new head, and a
  waiting member whose only problem is its base is rebased by nobody
  ([#26263](https://github.com/hivecommons/hive/issues/26263), built as
  `auto_merge.pr_overlap.outside_trains_first`, on by default). Such a
  waiting member is not offered at all: it is on the lane's `withheld` list
  with reason `merge_train_waits_for_front` and the line "merge train · 3rd
  of 5 · rebased when it reaches the front", and the relay's fix selection
  leaves it out too. A priority item is exempt and is offered, to be rebased,
  even while it waits. A waiting member with a defect of its own is still
  offered, marked `merge_train_no_rebase`: fix the defect, do not rebase or
  update the branch. Train members come after the pull requests outside
  trains only while more than `outside_trains_threshold` (default 0) pull
  requests outside trains are ready or up for rework in the same repository,
  and no member waits for ever: one that has been in its stage for
  `train_member_max_wait_minutes` (default 240) is handed out like a pull
  request outside trains — a member with no stage record is counted from when
  the hive first saw it in a train, a time kept in memory, so a restart
  starts it again. The whole rule, its settings and where else it
  applies are [outside merge trains first](hive-merge.md#outside-merge-trains-first).
- **What the board shows.** A row a worker holds reads `Remediating` and names
  the worker (login, role and instance) through the live-holder rule every
  070 and 072 row follows; the lane row carries `claimed_by`; and the roster
  lists the item under that worker.
- **The pushed head.** A worker adds signed-off commits on top of the branch
  and never force-pushes it. The new head is a new head like any other: the
  review verdict is keyed by head, so it is reviewed again (or carried only
  under the content rules that apply to every head), CI runs, and the merge
  gates read the result. The sign-off check passes mixed sign-offs on a
  bot-authored PR. A rebase-then-merge follow-through that sees a worker's head
  fails closed with `foreign-head` instead of merging content the approval
  never saw.

`contribute.hive_authored_rework: false` restores the lane to this hive's
owners' 072 rows and switches the resident fixer's half of the one-fixer rule
off with it.

The worker also announces itself through
`POST /api/contribute/worker-presence` for its whole life
(`HIVE_SCANNER_PRESENCE=0` disables it), so an idle scanner shows up in
All agents as a runner with no active items, exactly as a reviewer farm
worker does. Presence is display only and is never a claim, with one
exception: once a lane claim's last renewal is older than the presence window
(possible only when `hub.clanker_lane_claim_ttl_s` is configured longer than
that window), the worker's own unexpired presence row is what keeps the claim
from being released as `holder_not_live`. A worker that renews its claim is
never released that way, so disabling presence is safe at the default TTL; on
a hive with a TTL longer than the presence window, leave presence on.

## New work is shared round-robin across contributors

New work used to go to whichever worker asked first. Both hand-out paths are
pulls (a relay's `ready`, a lane worker's claim), so the contributor with the
most workers asked most often and took nearly all of it: one login's 50
scanner workers were busy while a second login's 2 scanners sat idle for hours
([#26265](https://github.com/hivecommons/hive/issues/26265)). With
`contribute.contributor_round_robin` on (the default) new work is dealt in
turn to **contributors** (GitHub logins), not to workers.

**What is rotated.** An unclaimed actionable issue, and PR rework nobody holds
(a fix-queue item served at a `ready`, a lane rework row, a lane claim on a PR
row). A renewal of a claim the worker already holds, a resumed task, an issue
the contributor's own unexpired lease or claim still names, a fix pushed to a
connected relay and an author's own recorded direction are not hand-outs of
new work and are not rotated. The rotation is kept per role lane,
so the scanner lane has one rotation whatever mix of relays and lane workers
serves it.

**Who counts.** A contributor is *waiting* while one of its workers asked for
work within `contribute.round_robin_turn_pass_after` (90s), passed every
worker-level gate, and was given nothing. Eligibility is not changed: the role
grant, the tier limits, a quota hold, a failure streak, the repository scope
and every per-item hold and cooldown decide exactly as before. A relay asks
with its `ready`; a relay that closes or is handed work stops counting at
once. A `ready` with `fix_only` — the steady state of a relay that has used
up its task batch — is an ask for rework only: its contributor waits on
rework alone, so only a rework item can be reserved for it, and its queued
fixes are filtered by whose turn it is like any other hand-out. A reviewer
relay's `ready` is an ask on the reviewer lane for heads in repositories its
repository scope and its `review.external_verdicts` grant cover; a head kept
for another reviewer is passed over, and a head kept for its own author is
released when that author's relay asks and cannot take it
([#26271](https://github.com/hivecommons/hive/issues/26271)). A lane worker
asks when it lists the lane with its `instance`
(`bin/scanner-worker.sh` sends `instance` and `sources` on its idle poll,
`bin/reviewer-farm.sh` sends `instance` alone on the reviewer lane); a
worker that holds a claim, or whose login is at the grant's `max_runners`, is
not waiting. A listing without an instance is not an ask, so an older worker
is never reserved anything, and is still refused an item reserved for another
contributor.

**Whose turn.** Among the waiting contributors, the one whose last turn is
oldest is next. When a worker asks about an item and such a contributor was
served less recently than the asker's, the item is **reserved** for that
contributor, its turn is spent, and the asker goes on to its next candidate.
A contributor is reserved at most one item per idle worker, so nobody is ever
kept from the rest of the queue: a login with 50 idle workers and a login with
2 are dealt items alternately until the smaller one's two workers are spoken
for, and the larger one takes everything after that at once.

**Which item.** The rotation never reorders anything. Each path walks its own
order (the operator pin, end-user, priority tier, age; the priority-items
arrangement of [#26224](https://github.com/hivecommons/hive/issues/26224)
where it applies) and asks about each item in that order, so the items are
dealt highest priority first: the contributor whose turn it is gets the higher
item, and an asker out of turn is never handed it. A **priority item** is
never reserved for anybody: the first eligible worker takes it. "Priority
item" is the verdict of the hive's one priority-items classifier
(`hub.priority_items`, [#26224](https://github.com/hivecommons/hive/issues/26224)):
a star from a counted role, an end-user customer's issue, or a high-priority
label. The rotation holds no definition of its own, so with
`hub.priority_items` off nothing bypasses a reservation. A fix-queue item and
a lane claim on a PR carry no labels at that point, so a star, or a priority
issue the pull request closes, is what marks those; a lane rework row uses the
verdict the lane already stamped on it.

**A reservation is bounded twice.** It is released at once when a worker of
that contributor asks and takes nothing (a relay's `ready` that ends
empty-handed; a lane worker's second listing since the reservation), and it
lapses `contribute.round_robin_turn_pass_after` after it was made, whoever is
waiting. Either way the turn passed on, is counted as `passed`, and the item
is anybody's. Nothing waits on an absent worker.

**Continuity.** Rework on a PR is kept for the contributor who opened it or
last worked it on this lane, for `contribute.round_robin_continuity_window`
(unset: the value of `contribute.rework_author_first_window`, 10m) from the
moment the PR came back, and only while that contributor is waiting. That
contributor takes it without spending a turn (`continued`). After the window,
when that contributor has no idle worker, or once its worker asked and did not
take it, the rework is shared in turn like any new work. It is a preference
with a time limit, never a lock.

**What a withheld worker sees.**

- A relay goes on to its next candidate. One that ends with nothing is
  answered `no_matching_work` whose `filtered` counts carry
  `contributor_turn`, `contributor_continuity` or `model_preference` (see
  [Model preference](contributor-relay.md#model-preference)), with the reason in
  `message` and `retry_after_s` (a third of the turn bound, 30s by default).
  A relay that reads `retry_after_s` asks again then instead of backing off to
  five minutes; a fix-only relay's `fix_only_no_fix` answer carries the same
  `message` and `retry_after_s`, and the relay honours the hint over its batch
  poll interval. The hive also sends it to an idle relay while an item is
  reserved for its contributor, or while another contributor is waiting on a
  lane that handed out work in the last ten turn bounds, because an item
  reserved for a relay that comes back in five minutes has lapsed long before;
  on a quiet lane relays back off as before.
- A lane claim is answered `409` with `status: "withheld"`,
  `withheld_reason` (`contributor_turn`, `contributor_continuity` or
  `model_preference`), `turn`
  (the contributor it is reserved for), `turn_until` and a plain `reason`
  ("another contributor's turn: ..."). The worker takes its next candidate.
  The lane page carries a `rotation` object: `enabled`, `turn`, `your_turn`,
  `waiting`, `turn_pass_after_s`, `retry_after_s`. A worker whose
  `HIVE_SCANNER_POLL_SEC` (a reviewer farm worker: `HIVE_REVIEWER_FARM_POLL_SEC`)
  is not below `turn_pass_after_s` polls every `retry_after_s` instead, so it
  still counts as waiting. At the stock 60s poll and 90s bound the poll is
  kept as it is.

**Where the state lives.** Per lane: the hand-out sequence, each
contributor's place in it, its `given` / `continued` / `passed` counts and who
last worked each PR, in `contributor-rotation.json` in the contributors data
directory beside the lane claim ledger. It is read back at start, so a restart
resumes the rotation where it stopped. Who is waiting and what is reserved is
not stored: every idle worker says so again on its next ask, within one poll,
and the next ask about an item reserves it again.

**Where to see it.** `GET /api/status` carries `contributorRotation` beside
`clankerAgents` (the All agents rows): `enabled`, `turnPassAfterS`,
`continuityWindowS` and `lanes[]`, each with `role`, `turn` and
`contributors[]` of `login`, `given`, `continued`, `passed`, `inFlight`,
`idleWorkers`, `reserved`, `turn` and `lastGivenAt`.

**The reviewer lane.** Review heads claimed on the REST lane are dealt in turn
to reviewer logins the same way ([#26271](https://github.com/hivecommons/hive/issues/26271)):
`bin/reviewer-farm.sh` names its worker's `instance` on each idle listing, so
a login with one or two farm workers is no longer outrun by a login with many.
A reviewer login waits only for heads in repositories its verdict grant
covers, and a review is never kept for the pull request's author (its own PR
is withheld from it, so a turn reserved for it is released by its next
listing, by a decline from the relay, or by the turn bound). The websocket
path (`offerClankerReviewTask`, a relay holding the reviewer role) rotates the
same way, under the same `contribute.contributor_round_robin` setting.

What a worker's row in All agents holds is decided by the lane claim
ledger, not by its last heartbeat: `GET /api/clankers/roster` pairs each
presence row with the live claims of its instance, shows the ledger's item
with the claim's expiry, and flags the row when the heartbeat and the ledger
disagree ([The live roster and what a row shows](contributor-relay.md#the-live-roster-and-what-a-row-shows)).
A reviewer farm worker sends its phase, the head under review and the
instance it claims as (`claim_instance`) with every beat, so the pairing is
exact; a worker that predates those fields is paired by its instance name.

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
```

The block is off and empty by default. A grant names one login and the role
`reviewer` (the only role a verdict grant may name). With no `repos`, as
above, the grant covers every repository this hive manages (`project.repos`
qualified with `project.org`): it is the scope `@managed`, resolved each time
the grant is used, so a repository added to the hive later is covered with no
grant edit and one removed from the hive is revoked
([#26099](https://github.com/hivecommons/hive/issues/26099)). That default
never reaches a repository the hive does not manage. This matches
`hub.clanker_agent_grants`, whose entries carry no repository list and so
cover every managed repository already.

To narrow or widen a grant, give it a `repos` list. A list means exactly the
scopes it names and is never widened by the hive:

```yaml
      - login: octocat
        role: reviewer
        repos:
          - owner/name
```

A scope is one of:

| Scope | Covers |
| --- | --- |
| `owner/name` | that one repository |
| `owner/*` | every repository under that owner |
| `@managed` | every repository this hive manages (`project.repos` qualified with `project.org`), resolved at request time. An omitted or empty `repos` means this |
| `*` | every repository the hive is asked about; use it only on a single-tenant hive. It is never implied |

Matching is case-insensitive on the repository and exact on the login: a scope
never widens which login holds a grant, and a login with no grant is still
refused. A grant's scopes are tried exact first, then `owner/*`, then
`@managed`, then `*`. Prefer the default (or `@managed`, or `owner/*`) over
enumerating repositories. A malformed scope is refused when the config loads
and when it is saved, and so is a `repos` list that holds only blank entries:
only a missing or empty list takes the default. Turning `enabled` on with no
grants still admits nobody. `PUT /api/config/review` stores a grant sent with
no `repos` as `repos: ["@managed"]`, so the saved file says what it means.

**Grant drift.** A grant that enumerates repositories falls behind when the
hive starts managing another one: PRs there are withheld from the reviewer
lane as `review_not_granted` and a verdict on them is refused. The hive never
edits an explicit list, so it reports the gap instead.
`GET /api/config/review` carries `external_verdicts.grant_coverage`, one entry
per grant in the same order:

| Field | Meaning |
| --- | --- |
| `login` | the grant's login |
| `effective_repos` | the scopes the grant is matched with: its `repos`, or `["@managed"]` when it has none |
| `covers_all_managed` | `true` when the grant carries `@managed` (written or defaulted) or `*`, so it cannot drift |
| `uncovered_managed_repos` | the managed repositories the grant does not reach; empty when it reaches all of them |

Settings, Features, Review Gate, *External review verdicts* shows the same gap
under the grant's repositories ("Not covered: ..."). To close it, add the
repositories, or add `@managed` (or remove the list) so the grant follows the
managed set. `grant_coverage` is read-only: a `PUT` that carries it ignores it.
The authenticated status payload's health summary carries the same condition as
the `review_verdict_grants` warning check only while external verdicts are
enabled; a disabled farm produces no grant warning.

Submit one perspective per request:

```bash
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  --data-binary @verdict.json \
  "$HIVE_URL/api/contribute/review-verdict"
```

The body is `{repo, number, head_sha, body, report}`, where `report` is one
JSON verdict object for one perspective at the reviewed head (or an array of
them, one per perspective), plus the optional `role` and `instance` of the
reviewer-farm worker that claimed this PR's review lane (the hub composes the
claim holder as `login#instance`) and the optional `post_comment`. The response
carries `ok`, `status`, `reason`, `perspective`, `head_sha`, `comment_posted`,
`comment_deferred`, `recorded` and `github_username`.

`post_comment` (default `true`) is the per-perspective delivery option.
`false` runs the same admission and recording path - the same head binding,
validator, duplicate guard and receipts - and skips only the comment, so a
reviewer that judges one perspective at a time advances the Activity Monitor's
"Review n/5" chevrons step by step; the response reports
`comment_deferred:true` while the head's perspective coverage is incomplete.
The submission that completes coverage posts the ONE aggregated comment over
every perspective's report on file for that head, with the same footer a
combined submission posts. A repeat of a perspective already recorded on a
fully covered head, when that comment failed to post, posts the still-owed
comment and answers `status:"comment_recovered"` with `recorded:false`; once
the comment is on the PR, further repeats are refused as duplicates. A `GET`
on the same path answers `{ok, post_comment}` so a client can detect the
option before it delivers a set one call at a time.

The hive applies the same admission a resident verdict gets:

- the caller is identified server-side; a bare `X-Hive-User` header is never
  accepted;
- the grant must cover that login and repository;
- the report must carry the `head_sha` it judged, and it must match the PR's
  current head;
- a reviewer may not review its own PR;
- one verdict per PR, head and perspective. A repeat is refused rather than
  overwriting the first;
- rate limits apply, per reviewer login and per PR, each over one hour. Each
  perspective verdict costs one admission, and a submission is admitted whole
  or not at all, so a refused one consumes nothing.

The reviewer limit scales with the fleet a login is granted to run. A reviewer
farm runs many workers behind one login, so the limit is sized from that
login's `reviewer` entry in `hub.clanker_agent_grants`:

| Login | Verdicts per hour |
| --- | --- |
| Holds a `reviewer` grant with `max_runners: N` (and `reviewer` is in `hub.clanker_agent_roles`) | `N` x configured perspectives x `review.external_verdicts.reviews_per_runner_per_hour` (default 6), or `reviewer_limit_per_hour` when that is larger |
| No `reviewer` runner grant, or a grant with no `max_runners` | `review.external_verdicts.reviewer_limit_per_hour` (default 30) |

With the built-in five perspectives a login granted 10 runners may submit
10 x 5 x 6 = 300 verdicts an hour, which is 60 complete reviews; one runner
comes to the base 30. The limit is keyed on the server-verified login only.
The `instance` a verdict names is asserted by the client, so it never sizes or
keys the limit: the budget is bounded by what an operator wrote on the grant.
A grant with no `max_runners` names no fleet size and keeps the base limit, so
set `max_runners` to size the budget.

The per-PR limit, across all reviewers, is configured perspectives x
`review.external_verdicts.pr_reviews_per_hour` (default 3: one full
perspective set plus two re-reviews of newer heads), or
`review.external_verdicts.pr_limit_per_hour` (default 10) when that is larger.
Both review rates accept 1 to 60.

Verdicts are serialised per pull request head. Submissions for different
heads are posted and recorded at the same time; two for the same head stay
ordered, and the second is refused `duplicate`. A submission that waits more
than 5 seconds behind another one on its head answers `503`
`status:"overloaded"` with `Retry-After` and `retry_after_s` and records
nothing; the client holds the verdict and sends it again, as it does for any
`5xx`. The forge calls on the route are bounded (8s reads, 10s post, 15s
record), and once a submission is admitted a client that hangs up does not
stop it between its post and its record. The rate-limit admission is handed
back when a submission leaves nothing behind (a failed post, a refusal found
after admission), so a retry is not charged for it
([#26188](https://github.com/hivecommons/hive/issues/26188)).

A `429` answers `status:"rate_limited"` with a `reason` naming the limit and
the settings that size it, a `Retry-After` header and the same whole seconds
in `retry_after_s`: the wait until the window has room for the whole
submission, so a client can hold the finished verdict and redeliver the same
payload after that wait; a refused submission consumed nothing. No wait is
named when the submission carries more verdicts than a limit admits in a
whole hour, because redelivering it unchanged cannot succeed. The shipped
`bin/hive-review-verdict.sh` does not act on the retry-after yet: it exits
non-zero on a `429` like any other refusal, and the caller decides what to do
with the verdict file.

The review is posted as a `COMMENT` review, never an approval. Refusals map to
`403` (unauthorized or author self-review), `409` (duplicate - except the
suppressed recovery above, which answers 200 with `status:"comment_recovered"`
- or `stale holder`, the verdict's worker instance no longer holding the lane
claim because it expired and another worker of the SAME login took the item
over), `429` (rate limit), `422` (malformed or stale head) and `502` (the post
or the record failed). The stale-holder check runs after the verdict grant and
never names another contributor's holder; a claim held by a different login
does not refuse a verdict.

`bin/hive-review-verdict.sh` wraps the route; the HTTP answer IS the delivery
result, and the script's exit status is the completion signal a caller checks:

```bash
bin/hive-review-verdict.sh --repo owner/name --number 42 \
  --verdict-file verdict.json [--body-file comment.md]
```

Exit 0 means the verdict is recorded: the hive answered 2xx with its own JSON
success answer (`ok:true` with `recorded:true`, or `status:"comment_recovered"`),
or answered a `409 duplicate` at the same head, which means it was already
recorded and counts as success, never as a retry. A 2xx with any other body,
such as a proxy's HTML page, is not a delivery and exits 1. Exit 3 is `red_ci`, a deliberate refusal on a head whose gating check
is red: surface it and do not retry that head. Exit 4 is a `422 malformed`
that survived the script's one repair (a summary over the schema's
2000-character cap is truncated and resubmitted once). Exit 1 is any other
refusal — a `stale_head` refusal means the PR moved past the judged head and
the remedy is re-reviewing the current head, and a `stale_holder` refusal
means another worker of the same login owns the head's review (see below) — an answer that is not the hive's JSON, or
a hive that stayed unreachable, kept answering 5xx or kept answering 429 until
the retry bounds ran out.

Which worker of a login may deliver a head: the first instance whose verdict
the hive admits for a head is its delivering instance. While that instance is
still on the item (it holds the live claim, or its heartbeat names the pull
request) every other instance of the same login is refused `stale_holder`,
the claim holder included. When no delivering instance is on the item, an
instance is admitted if no other instance of its login holds the live claim,
or if one does but its own heartbeat names the pull request: a worker whose
claim lapsed while it was alive and reviewing delivers its finished review
instead of having it discarded. A worker with neither claim nor heartbeat on
the item is the dead worker of a takeover and is refused. Two instances mix
in one head's verdicts only after the first has stopped, and then the
duplicate guard still keeps one verdict per perspective
([#26188](https://github.com/hivecommons/hive/issues/26188)).

A finished verdict is held, not discarded, while the hive is away. No answer
at all (connection refused, timeout) and any 5xx are retried with a doubling
backoff, and a `429` waits for the `Retry-After` header (or the body's
`retry_after_s`, or the backoff when the hive sends neither) and redelivers.
The duplicate guard makes a repeated POST safe. The hive's own decisions
(`duplicate`, `red_ci`, `stale_head`, `stale_holder`, `malformed`, 401, 403)
are never retried.

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_REVIEW_VERDICT_MAX_ATTEMPTS` | `9` | POSTs per call before giving up on an unreachable, 5xx or 429 answer |
| `HIVE_REVIEW_VERDICT_RETRY_BASE_S` | `5` | first backoff wait; doubles per attempt |
| `HIVE_REVIEW_VERDICT_RETRY_CAP_S` | `60` | longest single backoff wait |
| `HIVE_REVIEW_VERDICT_RETRY_BUDGET_S` | `540` | most seconds one call spends waiting, backoff and `Retry-After` together; a wait that would pass it ends the call at once |
| `HIVE_REVIEW_MODEL` | unset | the model that wrote the review; set as `review_model` on every report in the call, over a name the report already carries. The reviewer farm and a lane worker lent for reviews set it per turn |
| `HIVE_REVIEW_DELIVERY_LOG` | unset | file the client appends one JSON line to per delivery outcome (`delivered`, `duplicate`, `red_ci`, `stale_head`, `stale_holder`, `malformed`, `rate_limited`, `unreachable`, `refused`); the reviewer farm sets it per turn |

The defaults wait 315 seconds across nine attempts, which covers a hive
restart of several minutes, and keep one call under ten minutes. A caller
that wraps the command in its own timeout must allow that long.

It reads `HIVE_URL`, `HIVE_REVIEWER_TOKEN` and `HIVE_REVIEWER_TOKEN_FILE`.
A farm worker also exports `HIVE_WORKER_ROLE` (the role on its lane claim,
defaulting to `reviewer`) and `HIVE_LANE_CLAIM_INSTANCE` (its worker
instance), so the verdict carries the claim's `role` and `instance` for the
stale-holder check. The verdict file must be one object with a `head_sha`;
`--head`, if given, may only confirm that value, and a mismatch is refused.
`--body-file -` reads the comment from stdin; without it the report's
`summary` is used.

A reviewer that judges the PR from several perspectives should deliver each
one as it finishes, rather than batching the set:

```bash
# one perspective, recorded, no comment posted yet
bin/hive-review-verdict.sh --repo owner/name --number 42 \
  --verdict-file one-perspective.json --defer-comment
# the last perspective, with the review body: the hive posts ONE comment
bin/hive-review-verdict.sh --repo owner/name --number 42 \
  --verdict-file last-perspective.json --body-file comment.md
```

Each deferred call records exactly what a posting call records, so the
Activity Monitor's "Review n/5" chevrons advance 1/5, 2/5, 3/5, 4/5, 5/5
while the reviewer works. The submission that completes the head's
perspective coverage posts the single aggregated comment, covering every
perspective recorded on that head; no call ever posts one comment per
perspective. `--no-comment` is accepted as an alias of `--defer-comment`.
`--progressive --verdicts-file <array.json>` does the same for a caller that
already holds the whole set; on a hive that predates `post_comment` it falls
back to the single combined submission, never one comment per perspective.
`--defer-comment` cannot be emulated that way - on such a hive it would post a
comment of its own - so it refuses and tells the caller to submit the set once
with `--verdicts-file`. Both forms probe the hive first (`GET` on the verdict
path answers `{ok, post_comment}`).

## Run an adjudicator

The adjudicator works the hive-authored pull requests the hive escalated to
`needs-human` and gives each exactly one verdict: REPAIR, DE-ESCALATE,
RECOMMEND-CLOSE or HAND-OFF. A ClankeR holding the `adjudicator` role has its
own lane for that work, `adjudication_queue`. It does not read the review queue
and does not run review turns, although the agent's `role` is `reviewer`.

**What is in the lane.** The escalated half of the hive's own adjudicator's
work: the pull requests its kick hands it — escalated, authored by the hive,
and carrying none of `reviewer-passed`, `reviewer-recommend-close` or
`reviewer-handoff`, oldest first. Its kick also hands it the items that ask a
person ([Adjudicator recommendations](adjudicator-recommendations.md)), which
this lane does not carry: a farm worker takes those by naming the source
`your_turn`. `GET /api/contribute/role-work?role=adjudicator` lists them.
`offerable_total` is the lane's whole demand: every
pull request waiting for a farm adjudicator, including the ones another
adjudicator holds a claim on at that moment (each still needs the worker that
holds it) but not the ones a fixing lane, a relay, the hive's own fixer or a
reviewer holds — those are withheld as `in_flight` under "One pull request,
one worker" below. To size a pool, take the adjudicators holding a claim plus
the offers nobody holds; adding `offerable_total` to the busy workers counts the
held ones twice. It is a count of lane items, not a match on board text.
`lane_total` adds the withheld rows.

After a restart the lane is empty, with a `reason` that says so, until the
hive's first eval cycle has written the work list; claims answer `not_in_lane`
until then. It fills on its own.

Which agent gets the lane: the agent named `adjudicator`, and any agent whose
`role` is `reviewer` and whose `queue_effect` is `resolves`. An agent with role
`reviewer` and the default `gates` effect keeps the review queue.

**Level gate.** The lane is dormant below ACMM level 5, exactly as for the
in-pod adjudicator: the listing is empty and carries the reason, and claims and
verdicts are refused. At that level the `needs-human` queue belongs to people.
The gate reads the level in force for each repository
(`project.repo_policies[].acmm_level`, hivecommons/hive#28677): a repository a
repo policy holds below level 5 keeps its needs-human queue for people even on
a higher hive, and one held below level 6 is adjudicated without close
authority — the in-pod work list carries the `close: operator-only` note on
its rows, and a farm outcome never closes a pull request at any level.

**The per-kick cap.** The in-pod adjudicator takes at most three escalated rows
and three items that ask a person per kick, six in all. Each half's cap bounds
one agent's turn and is not applied to a farm: a farm worker
holds one claim and delivers one verdict per turn, and the pool is bounded by
`max_runners` on the grant. One pass per pull request is unchanged, because a
delivered verdict adds its label and the row leaves the lane for everyone.

**One ruling per head.** The hive's work list can lag GitHub by several minutes,
so the hive also records each delivered verdict against the pull request's head,
in the same ledger as the lane claims. From that moment the head is withheld
(`adjudicated_at_head`) from the farm and from the in-pod adjudicator, also
after a restart. It can come back when its head changes, or when the hive
records a new `needs-human` after the verdict; a pull request that still carries
a verdict label stays out of the lane either way. A closed or merged pull
request is not listed. The hive reads the pull request again when a claim is
taken and when a verdict arrives, so what the list missed is refused there.

**One pull request, one worker.**

- Two adjudicator workers: the second claim answers `held`, naming the holder.
- The in-pod adjudicator: a row a farm worker holds is left out of the in-pod
  work list and count; a row a kick handed the in-pod adjudicator is withheld
  from the farm (`in_pod_adjudicator`) for 30 minutes, renewed by each kick that
  hands it over again. With both running, the in-pod adjudicator takes the
  oldest rows up to its cap and the farm takes the rest. The hold
  starts when the kick is delivered. A kick that was deferred or withheld holds
  nothing. A lane opted into `standby.kick_failover` can also end the hold
  early: a kick-failover release ends it for the delivery that created it once
  that delivery's turn is classified over.
- Reviewer workers: a pull request under a live review claim cannot be claimed
  for adjudication, and one under adjudication cannot be claimed for review or
  offered to a relay for review.
- Fixing lanes (scanner rework, `ci_queue`, the fix queue): the existing
  one-fixer rule covers the adjudication lane in both directions.
- The listing follows the same rules: a pull request a fixer or a reviewer holds
  is withheld as `in_flight` with its holder and does not count in
  `offerable_total`. It is offered again once that work ends without a new head.

**Delivering the verdict.** The verdict is delivered with the release, by the
hive, not by the worker:

```bash
curl -sS -X POST -H "Authorization: Bearer $HIVE_SCANNER_TOKEN" -H "Content-Type: application/json" \
  -d '{"role":"adjudicator","repo":"owner/repo","number":42,"instance":"w1","outcome":"repair","reason":"rebased on the base and fixed the nil check; go test ./... passes"}' \
  "$HIVE_URL/api/contribute/role-work/release"
```

| `outcome` | The hive, with its own identity | `needs-human` |
| --- | --- | --- |
| `repair`, `de-escalate`, lift off (the default) | comments the verdict and its evidence under a first line naming the maintainer's step (confirm, then reply `/hive approve`), adds `reviewer-handoff` | kept |
| `repair`, `de-escalate`, lift on and the hive applied the label | comments the verdict and its evidence, adds `reviewer-passed` | removed |
| `repair`, `de-escalate`, lift on and a person applied the label, or its applier cannot be read | as with the lift off | kept |
| `recommend-close` | comments the recommendation, adds `reviewer-recommend-close` | kept |
| `hand-off` | comments the next step (`next_step`, one line) and the evidence, adds `reviewer-handoff` | kept |

`reason` carries the evidence and is required. The comment is written first and
the labels only after it, so a verdict is never visible to the hive without its
record. A verdict on a head that already has one is refused with `409`, status
`already_ruled` and `reason_code` `adjudicated_at_head`; one on a closed or
merged pull request with status `item_gone` and `reason_code`
`pull_request_closed`. Neither writes anything, and both free the claim. The
answer is also `409` when the caller does not hold the live adjudication
claim, when another release of that claim is already recording a verdict, or
when the lane is dormant, `400` for an incomplete verdict, and `502` with
the claim kept when the forge read or write fails. If the comment was written
and only the labels failed, the next verdict on that head finishes those labels,
posts no second comment and answers `finished_earlier_verdict`. A release with any other outcome
frees the claim and writes nothing. A farm verdict never closes or merges a pull
request at any level: closing after `recommend-close` stays with the in-pod
adjudicator at level 6 or with a person.

The answer's `adjudication` object says what happened to the hold:
`needs_human_lifted` is `true` or `false`, and when it stayed after a `repair`
or `de-escalate`, `needs_human_kept` is `setting_off`, `person_applied` or
`applier_unknown`, with `awaiting: "maintainer_confirmation"` and the name of
the setting.

**What the grant means, and what it does not.** Permitting the role and
granting it to a login lets that login's ClankeR work the lane and record the
four verdicts. It does not let it lift `needs-human`. That is a separate
setting, off by default:

```yaml
hub:
  clanker_adjudicator_lifts_needs_human: false
```

- **Off (default).** A `repair` or `de-escalate` is recorded and handed to a
  maintainer. `needs-human` stays, `reviewer-handoff` goes on, and the comment
  opens with the maintainer's one step. A trusted merger's `/hive approve`
  lifts the hive's own `needs-human`, removes `reviewer-handoff` and adds
  `reviewer-passed`, exactly as for a hand-off. The pull request leaves the
  lane either way: one pass per pull request.
- **On.** The hive lifts a `needs-human` it applied itself as soon as the
  verdict is delivered, and the pull request can merge on green with no person
  involved. A `needs-human` a person applied is never lifted by a ClankeR
  verdict, and neither is one whose applier the hive cannot read. A lift is
  final for that head: the stall fallback does not ask a person again for a
  reason that was on record when the verdict arrived. A new head or a new reason
  still does, and the sentinel reasons always do.

The setting is an owner-only write (`PUT /api/config/governor/hub` with
`{"clanker_adjudicator_lifts_needs_human": true}`, or the toggle under the
role list in **Settings**), is audited under its own action, and applies to
the next verdict without a restart. The owner's one-click authorize in All
agents adds the role and the grant and never changes it. Turn it on only when
every login holding an `adjudicator` grant is one you would let release that
gate.

What else bounds a farm verdict, and what does not:

- It is accepted only from the worker holding the live adjudication claim, and
  a claim is granted only on a row the lane lists: escalated, authored by one
  of the hive's own identities, with no earlier verdict label. A person's pull
  request is never in the lane. The row is not checked again when the verdict
  arrives, so a label a person changes while the claim is live does not stop it.
- A reviewer's `requires_human` on a head is not answered by a verdict: it is
  held by the review record, not by the label, and still needs a person's
  approval of that head.
- There is no per-repository scope on the grant, no hourly verdict limit
  beyond one verdict per pull request and one claim per worker, and a verdict
  is recorded on the head the pull request has when it arrives, not the head the
  worker read. The lane holds only the hive's own pull
  requests, so a worker whose login is one of the hive's identities rules on
  pull requests that login authored; there is no self-review refusal here as
  there is on the review queue.
- The grant does not admit `reviewer`, and it gives no write access by itself:
  a repair is pushed with the worker's own forge credentials.

**The worker.** `bin/scanner-worker.sh` runs any role with a pull-request lane;
set `HIVE_SCANNER_ROLE=adjudicator`. It claims one item, gives the agent the
adjudication contract, reads one verdict line from the outcome file
(`repair <evidence>`, `de-escalate <evidence>`, `recommend-close <evidence>`,
`hand-off <next step> || <evidence>`) and releases with it. The agent is told
not to comment, label, close or merge. A turn that reaches no verdict releases
the claim and leaves the pull request with a person. A reviewer farm started
with `HIVE_REVIEWER_FARM_ROLE=adjudicator` asks the hive for the role's lane
and hands the worker over to `scanner-worker.sh`, so an existing farm
deployment needs no new entrypoint; the farm's `HIVE_REVIEWER_FARM_REPOS`
allowlist goes with it as `HIVE_SCANNER_REPOS`. The worker registers presence under role
`adjudicator`, which is the group it appears in under All agents, idle or not;
while it holds a pull request the row reads
`working on: owner/repo#42 (adjudication)`. Its log says what the hive did with
each verdict: `verdict recorded for owner/repo#42 (outcome=repair
needs_human_lifted=false needs_human_kept=setting_off)`.

**Why a worker is not listed as working.** Presence is refused for a role that
is not permitted or not granted to the caller, so a farm started before the role
is enabled is never listed in All agents as an admitted adjudicator. It has no
ordinary row there; at most the hive lists it as not authorized, with the reason.
Either way it is running and does no work until the role is enabled. Its own
log carries the reason (`refused: agent role "adjudicator" is not permitted to
be run by a Clanker; add it to hub.clanker_agent_roles`). Permit the role and
grant it (Settings, the hub configuration, or
`POST /api/contribute/clanker-grant` with
`{"login":"<login>","role":"adjudicator","action":"authorize"}`, which does
both); the worker's next poll passes the gate and its ordinary row appears
within one heartbeat.

**Sizing a pool.** Size on `offerable_total` of
`GET /api/contribute/role-work?role=adjudicator`, one worker per item, between
a floor and a ceiling you choose, and bound the login with `max_runners` on
its grant. The board's count of pull requests whose review state reads
adjudicating is not the lane: it also counts pull requests already handed to a
person or already ruled on. The adjudicator's queue effect is `resolves`, so
Drain mode, which pauses agents that produce, does not pause it.

**Recording a recommendation.** For any item that asks a person, an
adjudicator can record what it recommends with
`POST /api/contribute/role-work/recommendation`. The hive checks an approval
against facts it reads itself. The record, the checks and what a reader sees
are in [Adjudicator recommendations](adjudicator-recommendations.md). The same
worker is handed those items when it names the source `your_turn`, which
`bin/scanner-worker.sh` does by default. A worker with its own
`HIVE_SCANNER_REST_SOURCES` must add it. `offerable_total` counts them only for a
worker that names the source.

## Point Clankers at CI work

CI work is per pull request (a failing check on a specific head), not per
issue, so the `ci-maintainer` role has its own lane, `ci_queue`, rather than
an issue lane. An operator who wants contributor Clankers to take CI work:

1. enables the `ci-maintainer` agent and adds `ci-maintainer` to
   `hub.clanker_agent_roles`;
2. grants it per login in `hub.clanker_agent_grants`, to a login that can
   push to the pull requests it will take (below).

Nothing about the CI lane widens the gate, and there is no second queue to
wire: the lane is built on every read from the actionable snapshot the hive's
last evaluation cycle stored, so a PR that went green since that cycle is
still listed until the next enumeration lands and the claimant must re-check
`head_sha` and the checks before pushing. The role's worker is the lane
worker, not a relay: the contribute websocket refuses a `ci-maintainer` relay
issue work with `agent_role_no_work_lane` (this lane's items are pull
requests, never issues), so a CI Clanker runs as

```bash
bin/clanker-run.sh --role ci-maintainer [--count N]   # the launcher reads the
                                                     # role's lane and starts
                                                     # the lane worker
HIVE_SCANNER_ROLE=ci-maintainer bin/scanner-worker.sh run   # the same worker,
                                                            # started directly
```

A reviewer farm started with `HIVE_REVIEWER_FARM_ROLE=ci-maintainer` hands
its workers over to that lane worker on its own, exactly as it does for the
adjudicator. The lane the worker polls — and what an operator can read by
hand — is

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/role-work?role=ci-maintainer"
```

This section is the one description of the CI lane's contract; the
operator-side guidance in [Pointing a ClankeR at CI
work](contributor-relay.md#pointing-a-clanker-at-ci-work) links here rather
than restating it.

Each item carries `repo`, `number`, `head_sha`, `author`, the failing check
names in `failing_checks`, their `failing_check_run_ids` (kept only in the
process that enumerated them: after a hive restart the list is empty until
the first evaluation cycle, and `checks_url` is the log link that always
works), a `checks_url` log link on the PR's own forge (on GitHub the head's
checks page; on another forge the PR's own page, where it shows its
statuses), `ci_state` (`red` or `unstable`), the PR's `labels`, its stage when
the stage engine has seen it, a `claim_key`, and `claimed_by` /
`claim_expires_at` while another worker holds it. Claiming is exclusive, so
two Clankers cannot take the same PR: the second gets `409` and the holder's
name. The lane is re-read at claim time, so a PR whose checks went green
between listing and claim is refused once a newer enumeration has landed (inside
one cycle it stays claimable, so re-check `head_sha` and the checks before
pushing).

The page also says how current it is. The lane is served from the last stored
enumeration, which can be a last-good copy for repositories GitHub refused
transiently or the copy a restarted hive read back from disk, so each page
carries `snapshot_generated_at` and, when any of that applies,
`snapshot_stale: true` with `snapshot_stale_repos`, `snapshot_stale_since` or
`snapshot_restored_at`. A worker that sees `snapshot_stale` re-reads the PR's
head and checks on the forge before claiming, because the red it is looking at
may already be green.

**Who pushes, and who can.** The claimant pushes the fix to the PR's head
branch with its own login; the claim issues no task credential and the hive
lends no key on this path (the lent key of the `fix-pr` task path is
websocket-task based and does not apply here). So a `ci-maintainer` grant
should go to a login with `write` or `admin` on the repository, or the PR's
author. A grantee without push rights ends the turn with a `not_writable`
report that names the head and what it still owes, and the hive withholds
that head from the lane until it moves, so the
same red PR does not come back every claim window (the report is recorded
against the head, exactly as a fix lane's nothing-to-push report is). The
push-rights table in [the contributor
relay](contributor-relay.md#rework-queue) says who can push to
which head branch. For the same reason a fork PR whose author did not allow
maintainer edits is not listed at all: only its author and the fork's owner
could push it. Neither is a red the hive has already triaged as not fixable by
a push (checks still running, external or transient failures, a
`[shared-ci]` incident, or every failing check also red on the base branch)
or a PR the hive's own fix dispatcher holds a pending fix on. An item the hive
has queued but not yet kicked its own fix for is offered with
`fixer_queue_position` / `fixer_queue_ahead`; a hold-gated PR is offered with
`held: true`, since its red can be repaired but its hold must not be lifted.
The hive's own held PRs are offered on purpose and mirror what the hive's own
fixer sees: the hold (a reporter-trust gate, a dashboard pause) is a decision
about merging, not about repairing the red, and the worker must leave it in
place. A held PR a person opened (not adopted in place at stage 074) is left to
its author and is not listed, and neither is a forward-merge sync branch
(`sync/v5-to-v6`, a namespaced variant, `topup/…`): a maintainer and the sync
workflow carry it, and a repair push would sign off other people's commits
([#29094](https://github.com/hivecommons/hive/issues/29094)).

**The turn's contract.** One turn works one claimed pull request: check out
its head (`gh pr checkout <number>`), diagnose the failing checks, and push
the fix to that same head branch with `git commit -s` — never a second pull
request, never a force-push, and no waiting on CI after the push. The worker
ends the turn by writing ONE line to its outcome file, and the release
carries it to the hive:

| Outcome line | What the hive does with the release |
| --- | --- |
| `pushed <what changed>` | Settles the item at the head the worker was handed: the lane does not offer it again while the checks re-run, and offers it again once the head moves. |
| `not_writable <what is owed>` | Withholds the head from the lane until it moves, so an unpushable head is not re-offered. |
| `no_work_needed <why>` | Withholds the head too: the red needed no push (already green, external, transient, or the base branch's own). Besides a moved head, this one also lifts when the checks end differently, a reviewer asks for changes, the pull request conflicts with its base, or its window lapses while it still needs work. |
| `blocked <owner/repo>#<n> <why>` | Withholds the head from the lane until it moves, with the item you named recorded as the reason, so a blocked red is not re-offered to the next worker every cycle. |
| `superseded <owner/repo>#<n>` | Verifies the report against the forge before acting on it, as on the fix lanes. |

The lane offers pull requests, not issues. CI-related issues (`workflow-failure`,
`ci-failure`, `nightly` and the like) stay on the hive's own `ci-maintainer`
agent and are not served by this surface: a relay that connects over the
contribute websocket with `role: ci-maintainer` is refused issue work with
`agent_role_no_work_lane` and a message naming this route, rather than being
handed CI-labelled issues by keyword. Operator guidance on how many CI
Clankers to run at once is in [Pointing a ClankeR at CI
work](contributor-relay.md#pointing-a-clanker-at-ci-work).

## Producer turns and Drain mode

Some roles are run as a one-shot **producer turn** instead of a relay: a
scheduler (for example one Kubernetes CronJob per role) starts
`bin/producer-entrypoint.sh`, which runs one bounded agent turn that files
issues and exits. The turn files on GitHub with the contributor's own token,
so the hive never sees the write and cannot stop the scheduler. The entry
point is the control point, and it asks the hive three questions, in the
order it asks them — the repository list is resolved before the turn is
asked for, so the question that starts the turn names the resolved list and
a role the hive covers nowhere skips the tick without consuming cadence:

1. `GET /api/contribute/role-trust?role=<role>`: may this identity run the
   role at all.
2. `GET /api/contribute/role-repos?role=<role>`: which repositories the
   role's turn covers
   ([#28769](https://github.com/hivecommons/hive/issues/28769)) — every
   repository the hive manages for the role, minus those a pause holds back
   entirely (write-restricting settings are named, not dropped). See [The turn's repository
   list](#the-turns-repository-list) below.
3. `GET /api/contribute/producer-allowed?role=<role>`: may a turn of this
   role start now — asked with the resolved list as `repos`, so while
   `governor.producer_repo_weighting` is on the hive weighs the
   repositories this run really rotates over
   ([#28991](https://github.com/hivecommons/hive/issues/28991)).

```bash
curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  "$HIVE_URL/api/contribute/producer-allowed?role=quality"
```

While [Drain mode](agent-configuration.md#drain-mode-producer-hold) is on:

```json
{
  "role": "quality",
  "allowed": false,
  "refusal": "producer_drain",
  "reason": "Drain mode is on until 2026-12-22T16:30:00Z: the quality producer turn is paused so the backlog can empty. It resumes by itself when Drain mode ends.",
  "github_username": "octocat",
  "queue_effect": "produces",
  "drain": { "engaged": true, "until": "2026-12-22T16:30:00Z" }
}
```

The `drain` block carries the deadline but never the operator's free-text
reason: that reason is owner-only (it stays behind `GET /api/producers/hold`
and the owner's status payload, as for every other Drain answer), so a
contributor holding a grant learns when Drain mode lifts, not why the
operator engaged it.

Like `role-trust`, the route answers `200` with `allowed:false` rather than a
`403`. Anything other than `allowed:true` means do not start a turn.

| Answer | What the entry point does |
| --- | --- |
| `allowed: true` | Runs the turn. |
| `allowed: false`, `refusal: "producer_drain"` | Runs nothing, stages no GitHub credential, logs `PRODUCER_RESULT role=<role> status=drained until=<deadline>` and exits `0`, so the scheduler records a clean run and does not retry. The next scheduled run asks again, so producers resume by themselves when Drain mode ends. |
| `allowed: false`, any other refusal | Logs `status=refused` with the hive's reason and exits `2`. |
| `404` | The hive predates the check and has no Drain answer to give: the turn runs, with a log line saying Drain mode cannot be honoured. |
| Any other failure | Exits `2` without a turn. A hive that cannot answer may be the stalled hive Drain mode is for, so the turn is not started blind. |

The hive answers from the role's class, not from the fact that the entry point
was the launcher. A role that produces work (`strategist`, `outreach`,
`architect`, `quality`, `sec-check`, `redteam`, `telemetry`, `guide`,
`operations`) is refused while Drain mode is on. A role that resolves or gates
work is allowed: the `dedupe` consolidation sweep and an `adjudicator` turn
keep running through Drain mode, even though they are scheduled through the
same entry point as the producers, and nothing has to be set on the job to
say so. An allowed answer during Drain mode still carries the `drain` block,
and the entry point logs that the turn ran while Drain mode was on and the
role's class.

A role on the hive's Drain exempt list (`governor.drain_exempt_roles`,
`brainstorm` by default) is never refused. While Drain mode is on, its answer
is `allowed: true` with `exemption: "drain_exempt"`, the `drain` block and a
`reason` saying it is exempt, and the entry point runs the turn.

The entry point reads its settings from the environment:

| Variable | Meaning |
| --- | --- |
| `HIVE_PRODUCER_ROLE` | The role to run. Required. |
| `HIVE_PRODUCER_REPOS` | Comma-separated repositories of the FALLBACK list, used only when the hive cannot be reached. The list a run rotates across comes from the hive (`GET /api/contribute/role-repos`, [#28769](https://github.com/hivecommons/hive/issues/28769)): every managed repository of the role, minus those a pause holds back entirely. Nothing needs to be set for a producer to cover every managed repository. Whichever list the run resolved — the hive's, or this fallback — is sent with the `producer-allowed` question as `repos`; while `governor.producer_repo_weighting` is on, the hive answers with `repo_weighting` and the focus and the prompt's list follow it, never outside the resolved list ([#28991](https://github.com/hivecommons/hive/issues/28991)). |
| `HIVE_PRODUCER_MAX_ISSUES` | Issue cap passed to the prompt: the most one turn files. Default `2`. The turn files under the LOWER of this and the hive's `governor.producer_max_issues` for the role (carried on the `producer-allowed` answer as `producer_max_issues`, [#28748](https://github.com/hivecommons/hive/issues/28748)); when the hive states no number this one stays the only cap. How often a turn runs is the governor's cadence, not this. |
| `HIVE_PRODUCER_TURN_TIMEOUT_S` | Turn deadline in seconds. Default `2400`. |
| `HIVE_PRODUCER_TURN_REPORT_TIMEOUT_S` | Bound in seconds on the entry point's asks of the hive — the `role-repos` question and one turn report (`POST /api/contribute/role-turn`) — so a slow hive cannot hold the job. Default `15`. |
| `HIVE_PRODUCER_PROMPTS_DIR` | Directory holding `<role>.md`. Default `/opt/clanker-prompts`. |
| `HIVE_PRODUCER_SECRETS_DIR` | Directory holding `contributor.env`, `litellm.env` and `reviewer-token`. Default `/opt/clanker-secrets`. |
| `HIVE_PRODUCER_WORK_DIR` | Working directory. Default `/work`. |

A deployment that mounts its own copy of the script (a ConfigMap, for
example) honours Drain mode only once that copy is replaced with this one:
the check is in the script, not in the image. A job already running when the
copy is replaced finishes on the old script; every run started afterwards
reads the new one.

A relay holding a producer role is held by the hive directly and needs no
change: its request for work is answered `task_unavailable` with reason
`producer_drain`, which every relay prints with its message. The producer
roles are `strategist`, `outreach`, `architect`, `quality`, `sec-check`,
`redteam`, `telemetry`, `guide` and `operations` unless the hive overrides a
role's `queue_effect`. This includes fix-PR rework: an `architect` relay, or
any other producer relay, takes none while Drain mode is on, and the rework
goes to the contributor's relays that resolve work instead. A `brainstorm`
relay is exempt and keeps being served.

## Producer turns and the governor's cadence

The same answer paces producer turns by the governor's mode
([#26195](https://github.com/hivecommons/hive/issues/26195)). The hive's own
agents follow a cadence per governor mode (`surge`, `busy`, `quiet`, `idle`);
a Clanker-run producer role follows the cadence of the same role, resolved the
same way. How it is resolved, and the `governor.clanker_cadence_classes`
switch, are in [Governor cadence for Clanker-run
roles](agent-configuration.md#governor-cadence-for-clanker-run-roles).

**The scheduler's schedule is only a polling tick.** Schedule the job every 5
or 10 minutes. Each run asks the hive, and the hive allows a turn only when
the role's cadence in the current mode has elapsed since its last turn. A
role whose cadence is `2h` in `quiet` runs once every two hours however often
the job fires; when the governor moves to a mode that pauses producers, the
next tick is told so and runs nothing. A tick that is told to wait exits in
about a second and stages no GitHub credential.

**A manual kick makes the next turn due.** Kicking the agent on the dashboard
also counts for the ClankeR that runs the same role: its next ask is allowed
even inside the interval, or in a mode that pauses the role. One kick is one
turn, and it expires after an hour if nothing asks. A task handed to the role's
relay does not use it up. Drain mode and an operator's pause of the agent still
win ([#28317](https://github.com/hivecommons/hive/issues/28317)).

When it is not time:

```json
{
  "role": "quality",
  "allowed": false,
  "refusal": "governor_cadence",
  "reason": "the governor cadence for role quality in busy mode is 30m (governor.modes.busy cadence); its last turn started 2026-12-22T15:00:00Z; the next turn is due 2026-12-22T15:30:00Z",
  "github_username": "octocat",
  "queue_effect": "produces",
  "mode": "busy",
  "next_allowed_at": "2026-12-22T15:30:00Z",
  "cadence": {
    "role": "quality",
    "mode": "busy",
    "queue_effect": "produces",
    "enforced": true,
    "cadence": "30m",
    "source": "mode_cadence",
    "interval_seconds": 1800,
    "paused": false,
    "due": false,
    "refusal": "governor_cadence",
    "reason": "the governor cadence for role quality in busy mode is 30m (governor.modes.busy cadence); its last turn started 2026-12-22T15:00:00Z; the next turn is due 2026-12-22T15:30:00Z",
    "next_allowed_at": "2026-12-22T15:30:00Z",
    "last_turn": {
      "turn_id": "quality-20261222T150000-9f2c41d07a1b",
      "transport": "one_shot",
      "by": "octocat",
      "started_at": "2026-12-22T15:00:00Z",
      "finished_at": "2026-12-22T15:12:40Z",
      "status": "ok",
      "issues_filed": 2,
      "issues_verified": 2,
      "reported": true
    },
    "last_asked_at": "2026-12-22T15:20:03Z"
  }
}
```

When it is time, the answer is `allowed: true` with the same `mode` and
`cadence` block (`due: true`) and a `turn_id`. **An allowed answer is the
start of the turn**: the hive records it then, so the next ask inside the
interval is refused even if the worker never reports anything, and two jobs
asking in the same minute cannot both run. To read the answer without
starting a turn (a dashboard, an autoscaler), add `peek=true`.

| Answer | What the entry point does |
| --- | --- |
| `allowed: true` with a `turn_id` | Runs the turn. Reports `started` before the agent launches and `finished` when the run ends, with the result status, how many issues were filed, and by name the issues and pull requests the turn opened, to `POST /api/contribute/role-turn`; both name the worker and the repository the turn focuses on. |
| `allowed: false`, `refusal: "governor_cadence"` | Runs nothing, stages no GitHub credential, logs `PRODUCER_RESULT role=<role> status=cadence_wait next=<time> mode=<mode> cadence=<cadence> refusal=governor_cadence` and exits `0`. |
| `allowed: false`, `refusal: "governor_paused"` (or `governor_cadence_invalid`) | The same, with `status=governor_paused next=none`. |
| `allowed: false`, `refusal: "turn_claimed"` | A lane worker already holds the role's due turn: runs nothing, logs `PRODUCER_RESULT role=<role> status=turn_claimed` and exits `0`; the next tick asks again once the worker releases the turn (see the cadence lane below). |
| `allowed: true` with no `turn_id` | A hive older than the cadence fields: the turn runs as it always did and nothing is reported. |

Drain mode is decided first: a drained producer is answered `producer_drain`,
whatever its cadence, and the answer still carries the `cadence` block.

A turn report is accounting, not permission:

```bash
curl -sS -X POST -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"role":"quality","turn_id":"quality-20261222T153000-5d0e8a13c7f2","phase":"finished","status":"ok","issues_filed":2,"issues_verified":2}' \
  "$HIVE_URL/api/contribute/role-turn"
```

It applies the same identity and grant gate as the producer check. A failed
report never fails the run, and the role is paced the same without it: the
dashboard then shows the turn as allowed by the hive and not reported by the
worker.

The cap on issues per turn is the LOWER of the hive's
`governor.producer_max_issues` for the role and the job's own
`HIVE_PRODUCER_MAX_ISSUES` ([#28748](https://github.com/hivecommons/hive/issues/28748)):
the hive states the number, the `producer-allowed` answer every turn already
asks carries it, and whoever runs the machine keeps the final say. The
governor has no per-mode issue cap; it decides how often a turn runs, not how
much one turn files. An external autoscaler that changes this cap from its own
backlog thresholds is a second opinion about the same question: while the
hive states a number the autoscaler leaves `HIVE_PRODUCER_MAX_ISSUES` alone,
and slowing producers down is better done by setting the cadence of the mode
(`policies: {produces: 2h}`, or `pause`) than by shrinking the cap.

### The cadence lane: a producer turn as one lane item

A producer role the lane table gives no item lane (`strategist`, `redteam` —
a `produces`-class role with no separable work stream) resolves to the
**cadence lane** ([#26319](https://github.com/hivecommons/hive/issues/26319)
step 5): its one unit of work is "a turn is due", and that unit is served by
the same role-work surface every other role uses, so the role needs no
scheduler-only entry point:

```bash
# One command, the role the only parameter, like every other runnable role:
bin/clanker-run.sh --role strategist --count 1
# ...or the role-generic lane worker directly:
HIVE_SCANNER_ROLE=strategist bin/scanner-worker.sh run
```

- **The listing** (`GET /api/contribute/role-work?role=strategist`) answers
  `lane: "cadence"` with exactly ONE item (`source: "cadence"`, the reserved
  repo spelling `cadence:turn`) while the governor's cadence for the role
  allows a turn to start, and ZERO items while it holds the role — with
  `refusal: "governor_cadence"` (or `governor_paused`), the cadence block
  (`cadence.next_allowed_at`) and the same sentence the producer check
  gives. `offerable_total` is therefore the queue-depth signal an autoscaler
  scales the role on: 1 when a turn is due, 0 when it is not — Drain mode
  answers `producer_drain` with zero items, exactly as it does for every
  other lane.
- **The claim IS the turn.** `POST /api/contribute/role-work/claim` on the
  turn item starts the role's turn record (the answer carries its
  `turn_id`) and restarts the cadence clock, exactly as an allowed
  `producer-allowed` answer does; a claim inside the interval is refused
  with the cadence's own reason — unless a dashboard kick is pending for the
  role, which makes the turn due at once. A second worker's claim is
  answered `held`, by name, and the claim renews and lapses like every lane
  claim.
- **Unpaced roles get the lane's own minimum.** A role the governor's
  cadence paces with nothing — no cadence set, an on-demand hive agent, a
  `continuous` cadence, or a class off `governor.clanker_cadence_classes` —
  is "due" on every ask, so without a floor the lane would offer the turn
  again on the next poll the moment a turn is released. The lane therefore
  spaces such a role's turns at least one hour apart, measured from the last
  turn's start (whichever entry point took the turn): the listing answers
  zero items with `refusal: "cadence_lane_min_interval"` and
  `cadence.next_allowed_at`, and a claim inside the hour is refused with the
  same sentence — here too a pending dashboard kick is the exception, and
  the turn is due at once. A governor cadence that does pace the role
  (interval, times or cron) always wins — the floor never holds a turn the
  operator's own cadence has made due, so set a cadence to pace a role
  differently.
- **The release ends the turn**: the outcome becomes the turn's status and
  the optional `issues_filed` / `issues_verified` counts and `issues` (the
  filed issues by name, as `owner/repo#number`) the release carries are
  recorded on the turn record, so the roster shows the last turn with its
  issue counts and links the issues.
- **Presence**: the lane worker announces the turn with kind `turn`, so a
  producer running turns shows on the roster the way a scanner or CI worker
  does.
- **The two entry points serialize.** While a lane worker holds the turn
  item, `GET /api/contribute/producer-allowed` answers
  `refusal: "turn_claimed"` and the scheduled entry point
  (`bin/producer-entrypoint.sh`) exits `0` with `status=turn_claimed`, so a
  CronJob and a lane worker of the same role cannot both run one due turn.
  Whichever claims first runs it; the other asks again on its next tick.

The lane worker's produce adapter renders the role's producer prompt
(`HIVE_SCANNER_PRODUCER_PROMPTS_DIR/<role>.md`, default `/opt/clanker-prompts`
— the same template and `@@ROLE@@`/`@@REPOS@@`/`@@REPO_OF_RUN@@`/
`@@MAX_ISSUES@@`/`@@USERNAME@@`/`@@HIVE_URL@@` substitutions
`bin/producer-entrypoint.sh` defines) and asks the agent to end the turn with
one outcome line (`filed <owner/repo#n> ...` or `none`); the worker verifies
the refs and releases the claim with the counts. `HIVE_PRODUCER_REPOS` is the
fallback rotation only — the repositories themselves come from the hive
(`GET /api/contribute/role-repos`, [#28769](https://github.com/hivecommons/hive/issues/28769)),
in both entry points alike. `HIVE_PRODUCER_MAX_ISSUES` keeps its meaning,
with one difference from the scheduled entry point: the lane worker does not
ask `producer-allowed`, so its `HIVE_PRODUCER_MAX_ISSUES` is the per-turn cap
alone — the hive's `governor.producer_max_issues` does not reach this form
([#28748](https://github.com/hivecommons/hive/issues/28748)). On Kubernetes either form works: the CronJob
(`HIVE_CLANKER_WORKER_KIND=producer`, see [Deploying and
scaling](clanker-deploy-and-scale.md)) or a lane-worker Deployment whose
replica count the autoscaler owns through the lane's `offerable_total`; mount
the role's prompt ConfigMap at `/opt/clanker-prompts` for the Deployment
form.

A role the governor does not hold to a cadence
(`governor.clanker_cadence_classes` without its class) is always due, so its
cadence lane paces it with its own one-hour minimum instead of offering the
turn on every poll — set a governor cadence for the role to pace it
differently. `brainstorm` (no queue-effect class) keeps its `none` lane: its
turns are not governor-paced Clanker work, so there is no due-turn item for a
cadence lane to serve.

`dedupe` has the cadence lane too, although its class is `resolves`: its one
unit of work is a repository-wide consolidation turn. On this lane it is held
to its own governor cadence (`24h` in the packs) even when `resolves` is not in
`governor.clanker_cadence_classes`, because nothing else bounds a turn; with no
cadence set it gets the one-hour minimum. A paused cadence or a paused `dedupe`
agent pauses the lane, and Drain mode does not. The scheduled entry point is
unchanged: `producer-allowed` holds a `dedupe` job to the cadence only when
`resolves` is listed, so either run one of the two forms or list the class. The
dashboard shows the lane's decision for `dedupe`: waiting or paused while the
lane holds it, even though a scheduled job would still be allowed.

### Relays

A relay holding a producer role is paced by the same decision. When the role
is not due, a request for work is answered `task_unavailable` with reason
`governor_cadence` or `governor_paused` and the same sentence the producer
check gives; a fix is not pushed to it either. A producer role whose lane
offers a relay nothing (`redteam`, `strategist`, whose lane is the cadence
lane) never reaches the cadence gate: since
[#26207](https://github.com/hivecommons/hive/issues/26207) such a relay is
answered `task_unavailable` with reason `agent_role_no_work_lane` ("nothing
due") on every `ready`, before selection, and is handed no fix either — the
role's turn is the one item its cadence lane offers on
`GET /api/contribute/role-work?role=<role>`, which a lane worker claims,
never the websocket selector. See
[Queue categories and mode policies](agent-configuration.md#queue-categories-and-mode-policies)
for the class and its `queue_effect: resolves` opt-out. One task handed
to the relay is one turn: the role's cadence clock restarts when a task
actually goes out,
so asking against an empty queue never spends a turn. A task the relay already
holds is not revoked. The turn is closed when the relay reports the task
complete or failed.

### The turn's repository list

Before it renders the prompt, the entry point asks the hive which
repositories the role's turn covers
(`GET /api/contribute/role-repos?role=<role>`,
[#28769](https://github.com/hivecommons/hive/issues/28769)): every
repository the hive manages for the role — the role's own scope when it
declares one, `project.repos` otherwise — minus those a pause holds back
entirely. Each restricted repository is named in the run's log with its
setting; a repository whose pull-request or auto-merge setting restricts it
stays in the list, because `open_prs` "off" (per repo, or
`project.open_prs: false` hive-wide) still allows the
analyse-comment-file-issues work a producer turn is for. The answer fills
the prompt's `@@REPOS@@`/`@@REPO_OF_RUN@@`
placeholders, so a worker-side `HIVE_PRODUCER_REPOS` is only the fallback
while the hive cannot be reached, and the fallback is reported in the log,
not silently honoured.

| Answer | What the entry point does |
| --- | --- |
| `repos` naming repositories | Runs the turn across that list; the worker-side list is not consulted. |
| `repos: []` | Authoritative, not an outage: the hive may have paused every repository, so the fallback must not override it. Runs nothing, logs `PRODUCER_RESULT role=<role> status=no_repos reason=hive-serves-no-repository-for-<role>` and exits `0`, like a drained run. |
| A refusal (`identity_unknown`, `agent_role_not_permitted`, `config_unavailable`) | Runs nothing, logs `status=refused` with the hive's reason and exits `2`. |
| `404` or any other failure, and `HIVE_PRODUCER_REPOS` is set | Runs the turn across the worker-side fallback list, with a log line saying the hive's list is unavailable. |
| `404` or any other failure, and no fallback is set | Runs nothing: a turn with no repository list cannot run. Logs `status=setup_failed reason=no-repositories-http-<code>` and exits `4`. |

The lane worker's produce adapter asks the same route and follows the same
rules: an authoritative empty answer or a refusal releases the turn as
failed without launching the agent, and so does an unreachable hive when no
worker-side fallback is set either.

### Upgrading

| Running | Behaviour |
| --- | --- |
| This hive, this entry point | Paced by the governor; turns reported. |
| This hive, the entry point from before turn reports | Paced by the governor from the moment each turn is allowed. The dashboard shows the turn as not reported, with no finish time or issue count. Its log says `status=refused` and it exits `2` on a cadence refusal, because it does not know the new refusal codes; replace it to get a clean `cadence_wait`. |
| This hive, an entry point that never asks `producer-allowed` | Not paced: the hive is never asked. Replace the copy with `bin/producer-entrypoint.sh`. |
| An older hive, this entry point | The answer has no `turn_id` and no governor refusal, so every run that is not drained runs a turn, as before — except that the role-repos route is missing too, so a job with no worker-side `HIVE_PRODUCER_REPOS` fallback ends `status=setup_failed` (`reason=no-repositories-http-404`) instead of running a turn: set the fallback or upgrade the hive. |

The hive does not infer a turn from the issues a role files on GitHub: that
would cost a search per role per ask, and the allowed answer already marks
the start of every turn of a worker that asks.

### Drainers

The gate is written by role, not for producers. Every role's cadence is
resolved, its turns are recorded and its row shows them; only the classes in
`governor.clanker_cadence_classes` are refused, except that the cadence lane
always holds `dedupe` to its own cadence. To hold drainers
(`scanner`, `adjudicator`, `dedupe`, `ci-maintainer`) to their cadence, add
`resolves` to that list. Know what that does before enabling it:

- **Repository coverage.** A drainer worker takes its repositories from the
  hive, not from a hand-kept list: `bin/scanner-worker.sh` resolves
  `GET /api/contribute/role-repos` every cycle and filters its lane by the
  answer, so a managed repository is covered on the next poll and only a
  repository setting (a pause) holds it out of the lane
  (hivecommons/hive#28769; see [Run a scanner worker](#run-a-scanner-worker)).

- **Relay selection.** A drainer relay would be handed one task per cadence
  interval for the whole role, not per relay: with a `15m` scanner cadence, a
  fleet of ten scanner relays would take one issue every fifteen minutes
  between them. The hive agent's cadence is the interval between kicks of an
  agent that then works its whole queue; a relay turn is one task. A drainer
  cadence meant for the hive agent is therefore far too slow for a fleet, and
  the role needs a cadence chosen for relays (or `continuous`).
- **Lane claims.** `GET /api/contribute/role-work` and
  `POST /api/contribute/role-work/claim` are not gated by cadence today, for
  any class: a lane worker claims items, and a claim is not a turn. Holding
  drainers to a cadence would need a decision about what a turn is for a lane
  worker (one claim, or one polling pass) before the lane can refuse on it.
  The one exception is the cadence lane: for a producer role with no item
  lane, and for `dedupe`, there is no item to claim but the turn itself, so the claim IS the
  turn (it starts the role's turn record and restarts the cadence clock) and
  the release ends it — see the cadence lane above.
- **Scheduled turns.** A scheduled drainer turn (`dedupe`, through the same
  entry point) is paced exactly like a producer turn as soon as its class is
  listed; nothing else changes.

## Run a hive doctor

A `hive-doctor` role lets a contributor's ClankeR diagnose a hive they do not
operate, explain the findings, propose fixes, and file actionable reports under
the contributor's own identity. The role ships in v6 and is disabled until an
operator grants it.

Enable it on the path that matches who asks for the role. A relay requesting
the role itself needs the ClankeR gate:

```yaml
hub:
  clanker_agent_roles:
    - hive-doctor
  clanker_agent_grants:
    - login: octocat
      role: hive-doctor
```

Since [#26319](https://github.com/hivecommons/hive/issues/26319) that is the
only path for a relay's own `HIVE_AGENT_ROLE=hive-doctor` request: without the
role in `hub.clanker_agent_roles` and the grant above, the relay is refused at
connect, exactly like any other role request.

For an owner "Acting as" assignment from the contributor card instead of a
relay's own request, the delegated list carries the role:

```yaml
hub:
  contribute_delegatable_roles:
    - hive-doctor
```

The delegated path also needs the matching per-contributor role grant on the
contributor's card. The `trusted` floor applies to both paths. A hive needs no
resident `agents.hive-doctor` entry; the config loader accepts the role
without one.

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
Its writes are attributed to the contributor's own GitHub identity. The CI
queue is no exception: a claim there grants nothing, and the fix it asks for
is pushed with the contributor's own login, which must already be allowed to
push to that pull request's head branch.
