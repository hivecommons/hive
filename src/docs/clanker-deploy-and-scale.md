# Deploy and scale ClankeRs as hive agents

A hive is a running service that watches your repositories and hands issues and
pull requests to AI agents, each with one job (a **role**): the scanner fixes
issues, the reviewer reviews pull requests, and so on. A ClankeR (Contributor
Relay) is a worker you run yourself, on a laptop or in a cluster, that connects
to a hive and does one of those roles under your GitHub login. It connects in
one of two ways: as a **relay**, which keeps a websocket open and is handed
tasks, or as a **lane worker**, which polls the hive over HTTP, claims one
item at a time and releases it when done. Since
[#26319](https://github.com/hivecommons/hive/issues/26319) the reviewer and
the issue roles run either way; the ci, adjudication and cadence lanes are
served by the lane worker alone (a relay asking for one is refused). The
lane worker is the one this page starts; a scanner worker pool is the whole
scanner fleet once widened to every source (below — its default is every
source wherever the worker's own turn is confined, and leaves issue work to
a relay only where it is not: a custom launch command, a host the sandbox
cannot run on, the operator's opt-out).

This page is the short path: get one reviewer and one scanner working, then
scale. Every setting is explained in full in
[Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md).

## Quick start

You need: a hive you can administer, a GitHub account for the workers
(`<login>` below), and a machine with `git`, `curl`, `jq`, `tmux` and a
signed-in AI coding CLI (the workers run `claude -p` unless you set
`HIVE_REVIEWER_FARM_AGENT_CMD` or `HIVE_SCANNER_AGENT_CMD`).

**1. Allow the roles and grant them to your login.** Nothing is allowed until
you write it down. Add this in the contributor relay section of the hive's
**Settings**, or in the hub section of the hive configuration:

```yaml
hub:
  clanker_agent_roles:
    - reviewer
    - scanner
  clanker_agent_grants:
    - login: <login>
      role: reviewer
      max_runners: 2
    - login: <login>
      role: scanner
      max_runners: 2
```

The `reviewer` role needs a contributor trust tier of `trusted` or higher;
`scanner` needs `contributor` or higher.

**2. Let the reviewer record its verdicts.** This is a separate grant in the
hive configuration. `@managed` means every repository the hive manages:

```yaml
review:
  external_verdicts:
    enabled: true
    grants:
      - login: <login>
        role: reviewer
        repos:
          - "@managed"
```

**3. Give the workers the hive URL and a GitHub token for `<login>`.**

```bash
git clone --branch v6 https://github.com/hivecommons/hive.git
cd hive
mkdir -p ~/.config/hive
read -rs token   # paste the GitHub token for <login>, then press Enter
# reviewer-token may instead hold a read-only token of <login>: a reviewer never writes.
(umask 077; printf '%s\n' "$token" > ~/.config/hive/reviewer-token)
(umask 077; printf '%s\n' "$token" > ~/.config/hive/scanner-token)
unset token
echo 'HIVE_URL=https://<your-hive-url>' > ~/.config/hive/reviewer-farm.env
printf '%s\n' 'HIVE_URL=https://<your-hive-url>' 'HIVE_SCANNER_REST_SOURCES=*' \
  > ~/.config/hive/scanner-worker.env
```

`read -rs` takes the token from the keyboard, not the command line, so it never
lands in the shell history. `HIVE_SCANNER_REST_SOURCES=*` lets this lone
scanner worker take every kind of scanner work, issues included, on a host
where the worker's own sandbox did not engage (no bubblewrap, another agent
binary, a custom launch command) — there the default without the pin is the
lane-only list (rework, the board's fixing rows, stale-claim takeovers),
leaving issue work to a relay pool
(see [Relays](#relays-instead-of-lane-workers)); the hub's one-issue and
one-fixer rules keep the two from double-pulling either way. Where the
worker's default launch runs confined (Claude's native OS sandbox, the same
posture the relay's local mode gives) or behind the contributor container
or the broker, the default is already every source and the pin changes
nothing.

A reviewer never writes to GitHub, so `reviewer-token` can be a read-only token
of `<login>`, separate from the scanner's. The reviewer's agent turns are not
given that token: they read and deliver through a read-only broker the worker
runs for each turn. To give them a read-only login for `gh` instead, set
`HIVE_REVIEW_TURN_TOKEN_FILE` in `reviewer-farm.env`
([what a reviewer turn can do on
GitHub](clanker-hive-agent-roles.md#what-a-reviewer-turn-can-do-on-github), which
also says what a Copilot reviewer needs). The reviewer farm needs git 2.32 or
newer, and `node` unless that variable is set, and refuses to start without
them.

**4. Check that the hive admits you, then start one worker of each.**

```bash
bin/reviewer-farm.sh gate
bin/reviewer-farm.sh start --workers 1
bin/scanner-worker.sh gate
bin/scanner-worker.sh start
```

If `gate` refuses, it prints the hive's reason. Fix the grant before going on.

**5. Confirm they work.** In the hive dashboard, open **All agents** in the
left menu: there is one row per login and role, and it expands to each live
worker and the item it holds. On the worker machine:

```bash
bin/reviewer-farm.sh status
bin/scanner-worker.sh status
tail -f ~/.local/state/hive/reviewer-farm/logs/worker-*.log \
        ~/.local/state/hive/scanner-worker/logs/worker.log
```

A working reviewer logs `claimed owner/name#N at <sha> (hub claim held)` and
later `finished owner/name#N`. A working scanner logs `claimed owner/name#N ...
from lane 'scanner'` and later `finished owner/name#N (outcome=...)`. A worker
with nothing to do polls again after its poll interval.

### Relays instead of lane workers

Any role can run as a relay instead of a lane worker, `reviewer` included.
Register once, then start the relay with the role:

```bash
export HIVE_HUB=wss://<your-hive-url>/contribute
just contribute-setup claude
HIVE_AGENT_ROLE=scanner just contribute-hive claude local
```

`bin/clanker-run.sh` starts several runners at once and gives each its own
instance name (the reviewer as farm workers; every issue role — scanner,
quality, guide, ... — as a lane worker where the worker can confine an issue
turn under the role's own policy, the backend is `claude` and a worker token
is readable, else as a relay, and `HIVE_CLANKER_ISSUE_ROLES=relay` always as a
relay):

```bash
bin/clanker-run.sh --role reviewer --count 2 --role scanner --count 2
bin/clanker-run.sh --status --role reviewer --count 2 --role scanner --count 2
bin/clanker-run.sh --stop --all
```

A scanner relay is handed issues and pull request fixes; the lane worker's
poll defaults to the lane-only sources wherever its turn runs behind no
boundary (a custom launch command, a host the sandbox cannot run on, the
opt-out), so a mixed fleet shares one queue — the relay takes the issues
(its local mode sandboxes the turn on public issue text) and the worker
takes rework, the board's fixing rows and stale-claim takeovers, while the
hub's one-issue and one-fixer rules keep them off the same item. Wherever
the worker's own turn is confined (its default launch now runs Claude's
native OS sandbox, the same posture the relay's local mode gives) or already
behind a deployment boundary (the contributor container, the broker), its
default is every source and the two channels collapse into one. A worker
pool with no relay beside it sets `HIVE_SCANNER_REST_SOURCES=*` to take
every source (the k8s template pins it, because a pod runs no relay).

### Different roles under one login

One login can run several relays at once, each in its own role, for example a
`scanner` relay and a `reviewer` relay. Three things make it work:

- Each relay asks for its own role with `HIVE_AGENT_ROLE`.
- Each relay has its own name on the hive: a named relay saved with
  `hivectl hives add <hive> --relay <name> --backend <backend> --model <model>`
  (no `--model` for `bob`, which picks its own),
  or a different `HIVE_SESSION` label per relay.
- On the hive, the owner sets **Acting as** on the contributor's card to
  **relay decides**. A role chosen for all relays applies to every relay of that login
  and overrides `HIVE_AGENT_ROLE`.

```bash
HIVE_AGENT_ROLE=scanner  hivectl relay start <scan-relay>
HIVE_AGENT_ROLE=reviewer hivectl relay start <review-relay>
```

A relay that asks for any role needs that role's grant (the quick start grants
`reviewer` and `scanner` in step 1) and is refused at connect without it. The full steps for the owner and the contributor, the Kubernetes
form, and the refusals a relay can print are in
[Run two or more ClankeRs with different roles under one login](clanker-hive-agent-roles.md#run-two-or-more-clankers-with-different-roles-under-one-login).

## Scale up

More replicas only help until one of these limits is reached. Check them in
this order.

| Knob | Where | What it does |
| --- | --- | --- |
| Replicas per role | `--workers N`, `--count N`, or the replica count of your Deployment | One worker holds one item at a time. |
| `max_runners` | on the grant in `hub.clanker_agent_grants` | The most relays of that role the login may have connected, and the most items its farm workers may hold claimed together. A claim over the cap is refused with `429 at_cap`. `0` or omitted means no cap. |
| Tier limits (ordinary relays only) | `hub.tier_limits.<tier>` with `max_concurrent`, `max_per_hour`, `max_per_day` | How many tasks one account's ordinary relay sessions may hold at once, per hour and per day. Defaults for `trusted`: 5, 30, 200. `0` means unlimited. Not metered for a ClankeR agent holding a granted role: it is bounded by `max_runners` alone. |
| Verdict grant repositories | `review.external_verdicts.grants[].repos` | A reviewer is offered only pull requests in repositories its grant covers. |
| Verdict rate limit | `review.external_verdicts.reviews_per_runner_per_hour` (default 6) and `reviewer_limit_per_hour` (default 30) | Verdicts per hour for the login: `max_runners` x perspectives x `reviews_per_runner_per_hour`. With no `max_runners` on the reviewer grant the login gets only the base 30 an hour, about 6 full reviews. |
| Per pull request limit | `review.external_verdicts.pr_reviews_per_hour` (default 3) | Full reviews of one pull request per hour, across all reviewers. |
| Poll interval | `HIVE_REVIEWER_FARM_POLL_SEC`, `HIVE_SCANNER_POLL_SEC` (default 60) | How long an idle worker waits before it asks again. |

**A granted ClankeR fleet is sized by its grants, not by tier limits.** A relay
admitted through a `hub.clanker_agent_grants` grant (the quick start's reviewer
and scanner) is neither refused by nor counted against `hub.tier_limits`, so
its bound is `max_runners` alone
([#26134](https://github.com/hivecommons/hive/pull/26134) made it so). Tier
limits still meter the login's ordinary relay sessions — general work, or a
delegated role the owner assigned with **Acting as** — and all of those under
one login share one account's row: twenty ordinary relays under a
`trusted` login still hold 5 tasks between them, and the other 15 stay
connected and idle. Raise `hub.tier_limits.<tier>.max_concurrent` (and the
hourly and daily values) for that tier before adding ordinary relays. Farm
workers are bounded by `max_runners`.

A verdict grant with no `repos` covers every managed repository (since
[#26100](https://github.com/hivecommons/hive/pull/26100)): an omitted or empty
list means `@managed`, resolved when the grant is used and bounded to the
hive's managed set. An explicit list means exactly that list.

### On Kubernetes

A layout that works: one Deployment per role, one worker per pod.

- **Relay roles:** `just contribute-k8s <namespace> relay.yaml` writes a
  Namespace, ConfigMap, Secret and Deployment for a relay. See
  [Kubernetes contributor workload](contributor-relay.md#kubernetes-contributor-workload).
- **Worker roles:** `bin/clanker-worker-k8s.sh` (or
  `just clanker-worker-k8s`) prints the manifest for any role, parametrised
  by the role alone ([#26319](https://github.com/hivecommons/hive/issues/26319)
  step 8): a Namespace, a ConfigMap and a `clanker-<role>` Deployment whose
  pod runs one worker. The role picks the turn adapter — `reviewer` runs the
  reviewer farm's worker loop, every other role the role-generic lane worker
  (`bin/scanner-worker.sh run`; a pod runs no relay, so every role works the
  lane pull directly — locally `bin/clanker-run.sh` starts the scanner on the
  lane worker too, wherever its turn is confined, and keeps every other issue
  role on the relay) — so the same command covers the whole fleet:

  ```bash
  HIVE_URL=https://<your-hive-url> bin/clanker-worker-k8s.sh scanner >scanner.yaml
  HIVE_CLANKER_WORKER_REPLICAS=2 HIVE_URL=https://<your-hive-url> \
    bin/clanker-worker-k8s.sh reviewer >reviewer.yaml
  # Before applying, add HIVE_CONTRIBUTOR_USERNAME to each generated
  # ConfigMap (see below): the agent turns commit and push as that login.
  kubectl apply -f scanner.yaml -f reviewer.yaml
  ```

  The GitHub token comes from a Secret `clanker-secrets` (keys
  `scanner-token` and `reviewer-token`; the command to create it is printed
  on stderr — no credential passes through the generator). Each pod mounts
  only its own role's key and runs `bin/clanker-worker-entrypoint.sh` in
  front of the worker loop to stage the agent turn's GitHub credential (the
  gh token cache, the git identity and credential helper). That staging
  needs the login the token belongs to, and the generator does not set it:
  its ConfigMap `data` carries only `HIVE_URL`, so add
  `HIVE_CONTRIBUTOR_USERNAME` to the ConfigMap yourself — that is the
  identity the agent's commits and pushes carry, and a fix-turn role
  (ci-maintainer, scanner) whose ConfigMap lacks it deploys workers whose
  agent turns have no git identity and cannot push or open their PR. A
  reviewer's turns do not use the staged credential (they never write to
  GitHub) and are not told where the mounted `reviewer-token` is: they read and
  deliver through a read-only broker the worker runs in the pod for each turn.
  Nothing has to be added for that. If the mounted token is read-only, you can
  hand it to the turn's `gh` and `git` instead with
  `HIVE_REVIEW_TURN_TOKEN_FILE: /var/run/clanker-secrets/reviewer-token` in the
  ConfigMap. The
  ConfigMap is open for your own non-secret keys (`AGENT_BACKEND`,
  `AGENT_MODEL`, `HIVE_CONTRIBUTOR_USERNAME`); a model API key is a secret,
  so give the container an `env[].valueFrom.secretKeyRef` (or an `envFrom`
  `secretRef`) entry instead of a ConfigMap key. The Deployment is named
  and labelled the way the
  [Clanker autoscaler](clanker-autoscaler.md) expects, so the autoscaler can
  own its replica count; then it is the one scaler — no KEDA `ScaledObject`,
  no HPA.
- **Producers:** the same generator with
  `HIVE_CLANKER_WORKER_KIND=producer` prints the one-shot turn as a CronJob
  (`bin/producer-entrypoint.sh`, one per role) instead of a Deployment, with
  the prompt ConfigMap to fill in and the Secret layout the entry point
  reads (`reviewer-token`, `contributor.env`, `litellm.env`). A producer
  takes its repositories from the hive itself
  ([#28769](https://github.com/hivecommons/hive/issues/28769)): the entry
  point asks `GET /api/contribute/role-repos` and rotates over every managed
  repository of the role that a pause has not held back entirely, so
  nothing needs to be set for full coverage.
  `HIVE_CLANKER_PRODUCER_REPOS` is optional — the comma-separated
  `owner/name` fallback list for a hive that cannot be reached:

  ```bash
  HIVE_CLANKER_WORKER_KIND=producer \
    HIVE_URL=https://<your-hive-url> bin/clanker-worker-k8s.sh quality >quality.yaml
  ```

  See
  [Producer turns and Drain mode](clanker-hive-agent-roles.md#producer-turns-and-drain-mode)
  for what the schedule does and does not decide.
- **Scale:** `kubectl scale deployment/<name> -n <namespace> --replicas=<n>`.

### Autoscaling

Size a role on its busy workers plus the lane's unclaimed offers, never on the
size of the backlog. The unclaimed offers are `offerable_total` less the listed
items with a live claim (`claimed_by` set, `claim_expires_at` ahead). See
[Work lanes](clanker-hive-agent-roles.md#work-lanes-what-a-role-may-take).

**One scaler per Deployment.** If two scalers own the same Deployment (for
example a KEDA ScaledObject and a script of your own), each undoes the other's
changes. Check with:

```bash
kubectl get scaledobject,hpa -n <namespace>
```

The repository ships a Clanker autoscaler with its manifests and a reference
page: see [Clanker autoscaler](clanker-autoscaler.md). It runs as one pod next
to the workers and sizes each role's Deployment from the
role's workers holding a live claim plus its lane's unclaimed offers (busy + the
share still waiting, so a pool never shrinks under in-flight work and never
counts a held item twice), clamped to a
`<ROLE>_MIN` and `<ROLE>_MAX` replica count per
role (for example `REVIEWER_MIN`, `SCANNER_MAX`). If you run it, it is the one
scaler for every Deployment it manages.

### Producers

Producer roles file new issues instead of closing them. If you run them on a
schedule (for example one Kubernetes CronJob per role), their throughput is the
schedule times the number of issues each run may file. Keep both low: every
issue filed is work for the scanners and reviewers.
`HIVE_CLANKER_WORKER_KIND=producer bin/clanker-worker-k8s.sh <role>` prints
that CronJob from the same worker template as the lane Deployments, with the
prompt ConfigMap to fill in. The repositories a run rotates across come from
the hive (`GET /api/contribute/role-repos`,
[#28769](https://github.com/hivecommons/hive/issues/28769));
`HIVE_CLANKER_PRODUCER_REPOS` only sets the fallback list for a hive that
cannot be reached. The governor's cadence, not the schedule, decides how
often a turn really runs.

A role whose prompt ships in `src/deploy/clanker-producer/prompts/` (`redteam`
and `sec-check` today) gets that prompt instead of the placeholder. A running deployment keeps
the prompt it has until you update its ConfigMap, so after the file changes run
this from an up-to-date checkout. The next turn reads the new text:

```bash
kubectl -n <namespace> patch configmap <prompts-configmap> --type merge \
  --patch "$(jq -n --rawfile p src/deploy/clanker-producer/prompts/redteam.md '{data: {"redteam.md": $p}}')"
```

`src/deploy/clanker-producer/focus/<role>.md` holds a role's focus areas for a
launcher that runs several passes per turn, each on one area. Such a launcher
reads them as `focus-<role>.md` from its scripts ConfigMap, which is updated the
same way:

```bash
kubectl -n <namespace> patch configmap <scripts-configmap> --type merge \
  --patch "$(jq -n --rawfile p src/deploy/clanker-producer/focus/sec-check.md '{data: {"focus-sec-check.md": $p}}')"
```

The multi-pass launcher is not the one this repository ships: `bin/producer-entrypoint.sh`
runs one pass a turn and reads no focus file, and no manifest here creates or mounts a
scripts ConfigMap. A deployment of this repository's own launcher has no step to do —
the patch above is for a deployment already running the other launcher, and bringing
the two launchers together is separate work.

The sec-check prompt runs `bin/cve-sweep.py` from the launcher's checkout of
this repository. The sweep's `--repos` is the prompt's `@@REPOS@@`, so it
covers the resolved list — the hive's `role-repos` answer, every managed
repository of the role that a pause has not held back entirely
([#28769](https://github.com/hivecommons/hive/issues/28769)) — and
`HIVE_PRODUCER_REPOS` only sets the fallback list for a hive that cannot be
reached. A repository the hive starts to manage is swept with nothing to set;
the hand-kept list this page used to describe is no longer how coverage is
decided.

A producer role with no item lane (`strategist`, `redteam`), or `dedupe`, can
also run as a lane worker: its cadence lane offers exactly one turn item while the
governor's cadence allows a turn to start and nothing while it holds the role
([details](clanker-hive-agent-roles.md#the-cadence-lane-a-producer-turn-as-one-lane-item)),
so `bin/clanker-worker-k8s.sh <role>` without the producer kind emits a
lane-worker Deployment whose replica count the autoscaler owns through that
lane's `offerable_total` — mount the role's prompt ConfigMap at
`/opt/clanker-prompts` for this form. The two forms serialize: while a lane
worker holds the turn, the CronJob's producer check answers
`turn_claimed` and the job skips the tick.

## Operate

**Is it healthy?**

- **All agents** shows one row per login and role with a count of live
  workers. A worker that stops heartbeating drops off within about two minutes.
- Compare what the lane offers with what is claimed:

  ```bash
  export HIVE_URL=https://<your-hive-url>
  export HIVE_REVIEWER_TOKEN="$(cat ~/.config/hive/reviewer-token)"
  curl -sS -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" \
    "$HIVE_URL/api/contribute/role-work?role=reviewer&limit=200" |
    jq '{offerable_total, lane_total, claimed: ([.items[] | select(.claimed_by)] | length), withheld: ([.withheld[]?.reason] | group_by(.) | map({(.[0]): length}) | add)}'
  ```

  Many items offered and few claimed while workers sit idle means a limit from
  [Scale up](#scale-up) is in the way. Nothing offered means there is no work
  for more workers. `bin/scanner-worker.sh lane` prints the scanner lane.
- Worker logs: `claimed ... (hub claim held)` then `finished ...` is a good
  turn. `NOT DELIVERED` means the review ran but no verdict reached the hive.
- `curl -sS "$HIVE_URL/api/contribute/role-trust?role=reviewer" -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN"`
  shows `allowed`, `running` and `max_runners` for your login.

**Pause producers when the backlog is large.** **Drain mode**, at the top of
the Agents list, pauses the hive's own producer agents and holds ClankeR
producers too
([#26131](https://github.com/hivecommons/hive/issues/26131),
[details](agent-configuration.md#drain-mode-producer-hold)): a relay in a
producing role is handed no task, and `bin/producer-entrypoint.sh` asks the
hive (`GET /api/contribute/producer-allowed`) before every turn and does not
start it while the hold is engaged. A producer turn started from a custom copy
of the entry point, without that check, is not held: suspend those CronJobs
yourself, for example:

```bash
kubectl patch cronjob <name> -n <namespace> -p '{"spec":{"suspend":true}}'
```

**Roll out a worker script fix.** A running worker keeps the copy of the
scripts it started with. After a fix to `bin/reviewer-farm.sh`,
`bin/scanner-worker.sh` or `bin/lib/lane-claims.sh`, restart local workers
(`stop`, `git pull`, `start`). Pods that fetch the scripts when they start
must be replaced:

```bash
kubectl rollout restart deployment/<name> -n <namespace>
kubectl rollout status deployment/<name> -n <namespace>
```

The Deployment's rollout strategy (`maxSurge`, `maxUnavailable`) decides how
fast that happens, and old and new workers run side by side until it ends.

**Stop everything safely.** A stopped worker ends its turn, releases its claim
and removes its row, so the item is offered to someone else at once.

```bash
bin/reviewer-farm.sh stop
bin/scanner-worker.sh stop
bin/clanker-run.sh --stop --all
```

On Kubernetes, stop any autoscaler first (or it scales the role back up), then
suspend producer CronJobs, then scale each worker Deployment to 0:

```bash
kubectl scale deployment/<name> -n <namespace> --replicas=0
```

To cut workers off from the hive side, remove the grant: workers re-check it
every cycle, and relays the grant no longer allows are disconnected when the
setting is saved. A worker that is
killed without a clean stop holds its item only until its claim lapses (60
seconds by default).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Ordinary relays sit idle and log `already at this hive's concurrent task limit for your level` | The tier limit is per account, and every ordinary relay session under the login shares it. A ClankeR agent holding a granted role does not log this: since [#26134](https://github.com/hivecommons/hive/pull/26134) it is bounded by `max_runners` alone. | Raise `hub.tier_limits.<tier>.max_concurrent` (and `max_per_hour`, `max_per_day`) for the login's tier, or grant the role so its relays run as ClankeR agents. Adding relays does not help. |
| Reviewers log `skipped owner/name#N: another holder has it in the hive` over and over, and several wait on the same pull request | Workers are running an old copy of the worker scripts that does not skip rows another worker holds or spread workers across the lane. | Update the checkout and restart the workers, or replace the pods (see [Operate](#operate)). An occasional line is normal: it is a lost race, and the worker takes the next row. |
| Reviewers log `skipped owner/name#N: the hive no longer offers it (review_settled)` | The claim a worker asks for right before its turn found the head no longer offerable — with `review_settled`, every configured perspective's verdict was already on file after the lane listing offered it, so the review was completed by somebody else in between ([#28079](https://github.com/hivecommons/hive/issues/28079)); the parenthesised reason is the lane's withheld code and can name another one. | Nothing to do: the turn is refused before it starts, so no tokens are spent, and the worker takes the next row. |
| Pull requests are listed under `withheld` with reason `review_not_granted` | The login's verdict grant does not cover that repository. | Add the repository, `owner/*` or `@managed` to `repos` in `review.external_verdicts.grants`, or leave `repos` empty to cover every managed repository. |
| A scale-up is undone a few minutes later, or never takes effect | Two scalers own the same Deployment. | Keep one. To keep a KEDA ScaledObject but stop it acting: `kubectl annotate scaledobject <name> -n <namespace> autoscaling.keda.sh/paused=true --overwrite`. |
| The autoscaler logs `lane unavailable` or `implausible offerable_total=N (valid 0..M for a board of K items)` | The lane read failed, or the lane offers more than the board-relative sanity bound (`LANE_OFFERABLE_BOARD_FACTOR` × the items on the board, at least `LANE_OFFERABLE_BOARD_SLACK`, ceiling `LANE_OFFERABLE_SANE_MAX`), so the reading is thrown away. | Check the hive is answering, then raise `LANE_OFFERABLE_BOARD_FACTOR` or `LANE_OFFERABLE_BOARD_SLACK` above your largest real backlog. |
| Workers log `could not claim ...` with HTTP `000` or `500` | The hive is not answering in time. `000` is no answer at all. | Check `curl -sS https://<your-hive-url>/api/health`. Do not add workers: they add load, and the ones you have back off and retry by themselves. See [When a worker route fails](clanker-hive-agent-roles.md#when-a-worker-route-fails). One cause, a long wait on the hive's integration-journal file lock, has been bounded to 2 seconds since [#26102](https://github.com/hivecommons/hive/pull/26102). |
| Claims are refused with `429` and `status: "at_cap"` | The login already holds `max_runners` claims for that role. | Raise `max_runners` on the grant, or run fewer workers. |
| Verdicts are refused with `429` and `status: "rate_limited"` | The login's hourly verdict limit is used up. | Set `max_runners` on the reviewer grant to the real fleet size, or raise `reviews_per_runner_per_hour`. |
| Two pull requests are opened for one issue | Known gap: assigning an issue to the hive owner does not keep agents that run under the owner's login off it. | Tracked in [#25983](https://github.com/hivecommons/hive/issues/25983). |

## Reference

- [Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md): grants,
  lanes, claims, the [reviewer farm](clanker-hive-agent-roles.md#run-a-reviewer-farm),
  the [scanner worker](clanker-hive-agent-roles.md#run-a-scanner-worker) and
  [review verdicts](clanker-hive-agent-roles.md#deliver-an-outside-review-verdict),
  with every environment variable.
- [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#capping-how-many-runners-a-contributor-may-run):
  trust tiers and what `max_runners` counts.
- [ClankeR contributor relay](contributor-relay.md): relay setup, backends and
  the Kubernetes workload.
- [`bin/` script index](../../bin/README.md): what each worker script does.
