# Contributor trust tiers and delegated agent roles

Hive exposes two related but separate authorization models:

- **ClankeR contributor trust tiers** on `/contribute` decide what a community contributor relay may claim.
- **Hub dashboard access roles** in **Manage Access** decide what an authenticated dashboard user may do to a hosted hive.

They intentionally overlap in names only where the capability is similar. A contributor's AI CLI still runs with the contributor's own GitHub identity and scoped credential; taking a role never grants the spoke agent's secrets.

## Contributor trust tiers

Contributor profiles carry a `trust_tier` field. The current tier order is:

| Tier | How it is reached | What it means |
| --- | --- | --- |
| `newcomer` | default self-registration | Rate-limited entry tier. Pre-park comments and issue bodies from this tier are not park-text provenance for the park re-check (see [maintainer-commands.md](maintainer-commands.md#when-a-parks-premise-moves)). |
| `contributor` | auto-promoted after 5 completed tasks with PRs | May claim default delegated roles such as `scanner`, `quality`, and `outreach`. |
| `trusted` | granted by an operator once a contributor reaches about 20 PR tasks; never automatic | May use higher-trust workflows and, with explicit grants, privileged delegated roles. Operators grant it with the tier dropdown on the contributor card under **Operations → Connected clankers**, which calls `PUT /api/contributors/{id}/trust`. |
| `merger` | maintainer/owner grant; it is not auto-promoted | May queue **other people's** PRs for Hive's auto-merge-on-green flow. |
| `advisor` | maintainer/owner grant | Advisory/invite tier; it is not ordered above `merger` for role-claim checks. |

### Who changed a tier, when and why

Every tier change — operator dropdown or `PUT /api/contributors/{id}/trust`
(optional `reason`), `POST /api/contributors/{id}/revoke`, the
newcomer→contributor auto-promotion, and the initial `newcomer` at
registration — appends `{tier, prev, at, by, reason, source}` to the
contributor record's `tier_history` (`by` is the operator login,
`hive:auto-promotion` or `hive:registration`; capped at the latest 50) and
writes an `audit.jsonl` event with `action: "contributor-tier-changed"`
carrying the same fields. Setting the tier a contributor already holds is a
no-op: no history entry, no audit line. `GET /api/contributors` returns
`tier_history`, and the Contributors view shows the current tier's provenance
("trusted since … · by … · reason") under and on hover of the tier chip.

The stage lane re-reads the author's registry tier on every sweep, including
for PRs parked on `needs-rebase`/hold/excluded labels, so a promotion or
demotion reaches every open PR on the next pass instead of sticking to the
`role/*` label a previous pass wrote.

The merger tier is deliberately **never allowed to own its own merge**. Queueing a PR as `merger` or `owner` is rejected when the authenticated dashboard user matches the PR author, and the auto-merge sweep re-checks the queued-by user before merging.

Task leases are also the unit for staged runs. A staged run stays on the same
server-issued lease while Hive advances its `stage` through `spec`, `plan`, and
`implement`; each advance or retry mints a new `task_gen`, so stale relays are
fenced the same way as a reassigned task. Plain tasks have no stage. Staged work
is offered only to relays that declare the `run-stage` relay capability, so an
old relay can continue normal work but is not silently handed a staged run it
does not understand.

### Audit attestation is voluntary

A hive can *ask* contributors to share their relay's local audit record
(`hub.contribute_audit_share_request`, shown on `/contribute` before setup and
advertised on `auth_ok`). Sharing is opt-in, per hive, with
`hivectl hives set <name> --share-audit <lifecycle|commands|reasoning>` (the
relay-side flag lands with the v6 follow-up to
[#13458](https://github.com/hivecommons/hive/issues/13458); until then no relay
sends `audit_share` and the hub is simply ready for it), and
never above the relay's capture level. Trust tier, role grants and admission do
**not** depend on it: a contributor who shares nothing is admitted exactly as
before. Making a minimum share level an admission condition is an open
governance question ([#13441](https://github.com/hivecommons/hive/issues/13441))
and is not implemented. See
[contributor-relay.md](contributor-relay.md#sharing-your-audit-record-with-a-hive---share-audit).

## Merger capability and setup

Operators grant merger from the hosted hive's **Manage Access** UI. The role sits between `read-write` and `owner` for dashboard access:

`read` < `read-write` < `merger` < `owner`

A merger inherits read/write dashboard access and can queue another contributor's PR. Queueing:

1. approves the PR as the Hive GitHub App,
2. applies the configured auto-merge label, and
3. lets the auto-merge sweep merge once the PR is clean, non-draft, and green.

Configure the label under `governor.labels.automerge`:

```yaml
governor:
  labels:
    automerge: lgtm
```

The default is `lgtm`, matching the Kubernetes/Prow convention. Hive creates the label on demand if it does not already exist.

Merger appears in contributor tier listings, profile badges, leaderboard tier filters, and the Credly milestone mapping so operators and contributors can see that it is a distinct maintainer-granted trust tier.

## Clanker-requested policy for outside PRs

Trust tiers describe contributors who already use the relay. The opt-in `project.issue_filter.reporter_trust.clanker_requested` policy covers the other side: untrusted people who open issues and PRs directly. Setup, config keys, and the exact behaviour are in [Steering outside PRs to the relay](contributor-relay.md#steering-outside-prs-to-the-relay-clanker_requested); the dashboard controls are under **Settings → Labels → Reporter trust**.

- **Issues:** the reporter-trust wait comment on an untrusted reporter's issue also points them at the relay's Basic setup guide.
- **PRs:** a PR from an author who is not approved for that repository, and that did not come through the relay, gets the repository's action. `park` (the default) labels it `clanker-requested` (configurable), holds it and posts one notice; `close` posts one close notice and closes it; `report` changes nothing on GitHub and records a "would close" audit entry. A repository can set its own action, or `off`, under `project.repo_policies[]`.
- **Human override:** removing the label, or a maintainer reopening a PR the policy closed, releases the PR permanently; Hive never parks or closes it again. A PR that came through the relay is never parked, closed or reported, even after its relay task has ended.
- **Always exempt:** PRs from the hive's App and identities, from GitHub bot accounts, and through the relay; no repository setting removes these exemptions or association approval.
- **Notices:** the close and park notices are editable hive-wide and per repository (with `{linked_issues}`, `{relay_setup_url}` and `{contribute_url}` placeholders, at most 4,000 bytes), and no PR ever receives the same kind of notice twice.
- **Safety and backlog:** automatic closes are capped at 60 per repository per hour (further PRs are parked instead), and an operator can close a repository's parked backlog after confirming the list.
- **Rollout:** run a repository in `report` first, read its `clanker_requested_would_close` audit entries, then switch it to `close`. On a hub-managed hive, upgrade the hub first, or its configuration sync drops the new settings.
- **Non-goals:** this is not a branch-protection change. It does not block pushes, change required reviews, or alter GitHub permissions. It acts only through Hive's own labels, comments and closes, and a maintainer can still reopen, review or merge any PR by hand.

### How trust tiers approve PRs

A trust tier approves a PR author only under all three of these conditions:

- **Approved tier.** The contributor's tier is in `clanker_requested_approved_tiers`. When the key is omitted, the approved tiers are `trusted`, `merger` and `advisor`, the tiers an operator grants. `contributor` (granted automatically) and `newcomer` (self-registered) approve nobody unless an operator adds them. A repository's own set under `project.repo_policies[]` replaces the hive-wide set there; an empty set means no tier approves anyone in that repository.
- **Verified login.** The contributor profile has proven it owns the GitHub login that opened the PR. An unverified profile in an approved tier does not approve that login; once verified, the author's next PR is approved.
- **Not revoked.** A revoked contributor never approves, whatever the tier set says.

A tier is one of three approval sources. GitHub association (or the reporter-trust `trusted_logins`) and the explicit `clanker_requested_approved_users` account list also approve, and any one source is enough. Approval for PRs does not change reporter trust: a tier here does not admit the contributor's issues or lift a reporter-trust merge hold.

Approval is checked when Hive acts. Raising a contributor to an approved tier applies from their next PR, and a parked PR stays parked until a person removes the label. Revoking a contributor or dropping their tier from the set never closes a PR that is already open: it is parked in a `park` or `close` repository and left alone in a `report` or `off` repository.

## Delegated ClankeR agent roles

A contributor relay can request an agent role with `HIVE_AGENT_ROLE` or the WebSocket `auth_response.role`. The `/contribute` UI labels this as **Acting as**. Operators may also assign a role directly from a contributor card; that owner assignment is shown as the active role and takes precedence over whatever the relay requested. Choosing **relay decides** in that control (API value `unassigned`) removes the owner assignment, so each relay uses its own request again from its next connect; **none (general work)** keeps an assignment that forces general work.

The menu has two groups. **This relay only** changes the relay on that card and is saved under the relay's name (its `HIVE_SESSION` label), so it still applies after a reconnect; relays that share a name share the choice. **All relays of `<login>`** changes every relay of that contributor and removes the choices made for single relays. A relay without a name offers only the second group.

Since [#26319](https://github.com/hivecommons/hive/issues/26319) a role the relay requests itself always runs on the ClanKeR path on a configured hub: the role must be in `hub.clanker_agent_roles` and the login must hold a `hub.clanker_agent_grants` entry for it, for every role, with `max_runners` as the fleet bound. See [Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md). The table and allow-list below govern the owner's "Acting as" assignments of delegated roles, which keep the delegation checks.

The current role gates are:

| Role | Minimum contributor tier | Extra grant required? |
| --- | --- | --- |
| `scanner` | `contributor` | No |
| `quality` | `contributor` | No |
| `outreach` | `contributor` | No |
| `ci-maintainer` | `trusted` | Yes |
| `sec-check` | `trusted` | Yes |
| `architect` | `trusted` | Yes |
| `supervisor` | never delegatable | N/A |

Hive also checks that the corresponding agent is enabled and that the role is in the hive-wide allow-list:

```yaml
hub:
  contribute_delegatable_roles:
    - scanner
    - quality
    - outreach
    - ci-maintainer
```

If the list is empty, Hive uses the safe default: `scanner`, `quality`, and `outreach`. Privileged roles must be both listed here and granted on the contributor profile. The owner UI exposes these grants as chips/check boxes; assigning a privileged role auto-preserves the matching grant so reconnects keep working.

This table governs an owner-assigned delegated role. A role a relay requests itself runs on the ClanKeR path instead, with its own `hub.clanker_agent_roles` and `hub.clanker_agent_grants` settings, and its own work lanes. See [Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md).

### Capping how many runners a contributor may run

A grant can also carry `max_runners`, the number of runners of that one role
the login may have connected at the same time:

```yaml
hub:
  clanker_agent_roles:
    - scanner
  clanker_agent_grants:
    - login: alice
      role: scanner
      max_runners: 2
```

The cap is per grant, not per role, because the grant already names one
identity and one role: an operator answering "how many may this contributor
run" never has to reason about another contributor sharing the limit. `0` or
an omitted `max_runners` is the default and means no cap, which is how every
grant written before this key existed keeps behaving.

The hive enforces the cap where a runner is admitted or re-admitted: the
relay's role claim at connect, task selection, a live role change, and the
heartbeat re-check. A runner over the cap is refused with a reason that names
`max_runners` and the limit. A runner already inside the cap is never counted
against itself, so its own heartbeat keeps passing. Runners are ranked by how
long they have held the role, so lowering the cap below the live count keeps
the oldest `max_runners` runners and refuses only the newer ones; the whole
set is never closed at once. The role-work HTTP claim
surface applies the same number to how many claims one login may hold at once,
and refuses a new claim at the cap.

`max_runners` is also the only concurrency bound on a ClankeR fleet. The
trust tier's `hub.tier_limits` row (`max_concurrent`, `max_per_hour`,
`max_per_day`) meters a contributor's ordinary relay sessions, counted per
account across all of its sessions. It does not meter a ClankeR-run agent that
holds its role: such a runner is not refused with `concurrency_limit`,
`hourly_limit` or `daily_limit`, and the tasks it holds are not counted
against the same account's ordinary relays. Before
[#26130](https://github.com/hivecommons/hive/issues/26130) the tier row
applied to both, so a fleet of granted runners under one login was held to
that login's `max_concurrent` (5 for `trusted` and `merger`) and the rest sat
idle on `concurrency_limit` with work queued. An owner-assigned relay working
a delegated role is still metered by its tier. A runner whose grant is revoked
is not moved onto tier metering: the hive closes it with `Clanker grant revoked`
and, since [#26319](https://github.com/hivecommons/hive/issues/26319), refuses
it at reconnect too if it asks for the role itself. If a granted login should not be able to
run an unbounded fleet, give its grant a `max_runners`.

The cap is enforced where the hive can count. The relay count covers
connected runners with a fresh heartbeat (the same rows the fleet view lists,
so a relay that died without a clean close stops holding a slot when it drops
out of the report). Local tools that read the review queue over HTTP without a
relay connection, such as the reviewer farm's workers, are not counted there
and `--role reviewer` in `bin/clanker-run.sh` is therefore not capped by the
relay check; the role-work claim surface does count them — every worker
instance's claim counts against the login's `max_runners` together, so a farm
sharing one login cannot multiply the cap by minting instance strings — and
refuses a new claim at the cap with `429 at_cap`. To see
what is actually running, the contributor card and Settings > Hub show the
live count next to each grant, and `GET /api/contribute/role-trust` returns
`running` and `max_runners` alongside `allowed`, which stays cap-blind.

For a set of local runners, `bin/clanker-run.sh` starts several role groups in
one operation, at a quantity per group:

```bash
bin/clanker-run.sh --role reviewer --count 4 --role scanner --count 2
bin/clanker-run.sh --status --role reviewer --count 4
bin/clanker-run.sh --stop --role reviewer --count 4 --role scanner --count 2
bin/clanker-run.sh --stop --all
```

Each group runs the existing entry point rather than a second worker loop: the
reviewer role runs `bin/reviewer-farm.sh worker <id>`, a role whose hive lane is
`ci_queue` (ci-maintainer) or `adjudication_queue` (adjudicator) runs the
role-generic lane worker `bin/scanner-worker.sh run`, as does the scanner
(`issue_lane`) whose turn that worker can confine, the backend is `claude` and a
worker token is readable (`HIVE_CLANKER_ISSUE_ROLES=relay` turns this off).
Every other role runs the relay through `just contribute-hive <backend> local` with `HIVE_AGENT_ROLE`
and `HIVE_CONTRIBUTOR_INSTANCE` set to `<role>-<n>` — including the issue roles
other than the scanner, because the worker's issue turn runs one policy
(`HIVE_SCANNER_POLICY`, default the scanner's) while the relay's payload
carries the role's own prompt. The launcher reads each
role's lane from the hive once per role, best-effort; when the lane cannot be
read the role falls back to the relay (the reviewer keeps the farm). A start
refuses to double-start an instance whose own pid record is live (the relay's
`contributor-relay.<role>-<n>.pid`, the farm's `pids/worker-<role>-<n>.pid`, or
the lane worker's `<clanker-state>/lane-workers/<role>-<n>/worker.pid`), never a
stale tmux session, and reports each instance it started.

### What a contributor receives in a role

A contributor acting as a role gets one assigned task, plus the role's guidance on how to do it. The guidance is not the resident agent's kick. The prompt has three parts, in this order:

1. **Framing.** The `[clanker-agent-role:<role>]` marker, then a sentence that says attribution stays with the contributor's GitHub identity and permissions stay those of the contributor's tier. Then the scope rule: the assigned task at the end is the only work for the session. The contributor ignores any instruction in the guidance to find other work, pick another repository, merge pull requests or dispatch sub-agents.
2. **Role guidance.** The role's kick template, resolved the same way as for the resident agent. It includes the hive's house style, the rule against discovering work with `gh pr list` or `gh issue list`, the work-tracker rules and the writing guide. It also carries two parts that are about the assigned task, not the role:
   - **Relevant Knowledge.** The `# Relevant Knowledge` section is primed from the assigned issue alone: its title and labels, with the role's knowledge scope and the usual byte cap. The hive log says what it searched and how many entries matched (`role guidance knowledge: primed from issue …`, or `nothing primed` with the reason); there is no fallback to general entries. A resident kick primes from its own work list instead. Priming for a contributor records nothing for the resident agent. It sets no kick summary and no primed-fact list, so the resident agent's mid-task advisor is not affected.
   - **Repository instructions.** `AGENTS.md` and the role's skills come from the repository the assigned task is in, not from the role's primary repository. For example, a contributor working `projectbluefin/common#1614` as scanner gets `common`'s `AGENTS.md`. The repository is found the same way as for a resident kick: a local checkout under `project.checkouts_dir` first, then the GitHub copy, with the same size caps. If the task names no repository, the primary repository's `AGENTS.md` is used.
3. **The assigned task.** The task prompt itself, which is the same as for a contributor without a role.

The guidance leaves out everything that belongs to the resident agent's session:

- the work lists: actionable issues and PRs, merge-eligible PRs and CI-failing PRs;
- the template sections that run the resident agent's session: *Priority Order*, *Workflow*, *Merge Sweep*, *Dispatching Fixes*, *CI Repair*, *File-Overlap Detection*, *Escalated PRs* and *Multi-Repo Coverage*;
- the GitHub App authentication block (`${GH_AUTH}`), the authorized-repos list, the workflow-push note and the task-MCP pointer, because all of them describe the resident agent's own token and CLI;
- the red-main notice, the fix-before-new and follow-up blocks, the in-flight and maintainer notes, the `MERGE POLICY` section, the claim rule, and the closing "Begin now" line.

Policy prose outside those sections that mentions the resident workflow stays in. For example, the shipped scanner template still opens with "fix bugs … using parallel sub-agents", and that is what the scope rule is there for. Donated standby work gets the same guidance, after the task, as its lane policy.

Building the guidance reads no queue: it makes no classification, triage or kick-summary call, and it records no kick summary or primed facts for the resident agent. Before this change, each role-delegated assignment built the resident agent's full manual kick, which ran a classification sweep over the hive's whole cached queue.

### Making the contributor the primary worker (`contributor_first`)

A delegated role runs **in parallel** with the hive's resident agent by default: the relay takes issues from the role's lane while the governor keeps kicking the resident agent, so the hive's own inference budget is still spent on that lane. To let contributors take the load *first*, set `contributor_first: true` on the agent. While at least one connected, healthy relay is acting as that role, the governor withholds the resident agent's kicks; once no relay has covered the role for `contributor_first_grace` (default 10m) the resident agent resumes on its normal cadence. The role must be delegatable (listed in `hub.contribute_delegatable_roles`, or one of the defaults), or the hive refuses to load. Budget pause and standby are unchanged — a covered lane is never reported as paused for budget. The agent's **General** tab in Settings exposes both `contributor_first` and `contributor_first_grace`, so this needs no `hive.yaml` edit. Details and the exact rules are in [Contributor-first lanes](agent-configuration.md#contributor-first-lanes-contributor_first).
