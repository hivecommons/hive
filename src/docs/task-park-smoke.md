# Task park and unpark: operator smoke test

`hivectl relay task park|unpark` (`relay.task_park`, #24846 H14) was validated by
CI only when it shipped (hub #25058, relay and hivectl #25064). Parked agents
live in the relay's memory, so the behaviour an operator cares about, what
happens on the contributor's machine and on the hive while a task is parked and
when the relay goes away, needs a live run. This page is the procedure and the
recorded result (#25180). The wire contract is in
[Parking](contributor-relay.md#pausing-a-task-and-handing-it-back-task_pause_v1-task_release_v1)
on the contributor relay page and the verbs in [hivectl](hivectl.md).

## Prerequisites

- A hive that advertises `task_park_v1`; it does so exactly when it advertises
  `task_pause_v1`. The relay prints the hub's capability list on connect
  (`Hub protocol 1.4; capabilities: …`); grep it for `task_park_v1`.
- A **headless** relay (`CONTRIBUTOR_MODE=headless`, or a headless-only
  backend). An interactive tmux-pane relay answers `park` with `unsupported`
  and leaves the task untouched: the pane is one session and cannot be set
  aside.
- A `hivectl` at least as new as the relay. `hivectl relay task` reads the
  relay's instance directory, `~/.config/hive/instances/<name>/`, for
  `relay-status.json` and the `contributor-relay.*.pid` record, and resolves
  `<name>` through `profiles.yml`. A relay started with `hivectl relay start`
  lays this out itself. A relay launched by hand (`node bin/contributor-relay.js`
  with `HIVE_CONTRIBUTOR_INSTANCE=<name>`) writes its pid record in the shared
  config directory and its status wherever `HIVE_RELAY_STATUS_FILE` points, so
  set `HIVE_RELAY_STATUS_FILE=~/.config/hive/instances/<name>/relay-status.json`
  and link or copy the pid record into that directory, or `hivectl relay status
  <name>` reports `stopped`.
- The relay must hold a real task: a synthetic or local-only task cannot be
  parked.

## Run

1. **Hold the slot empty.** `hivectl relay intake <name> --stop`. On
   `task_parked` the relay frees its slot and asks the hive for work at once;
   with intake stopped the `ready` is not sent, so the smoke test never pulls a
   second real task that an `unpark` would then find `slot_busy`. Skip this
   step only if you mean to test running a second task beside the parked one.
2. **Park.** `hivectl relay task park <name> <task-id> -o json`, with
   `<task-id>` from `relay status -o json` `tasks[].id`. Expect `ok: true`,
   `changed: true`, the task row `state: parked` with `paused_at` and a
   `hold_deadline` of `paused_at + contribute.pause_max_hold_s`, and the relay
   state `idle`. On the machine the agent's process is stopped (`ps` state `T`)
   under the still-running relay. The relay log reads `Paused …: agent frozen`,
   `Task control: park <id>: sent.`, `Parked …: its agent stays frozen and the
   relay takes new work.`, then `Requesting work from <hive>
   (trigger=task_parked)`.
3. **Unpark.** `hivectl relay task unpark <name> <task-id> -o json`. Expect
   `ok: true`, `changed: true`, the relay state `working` with the same task
   `state: running` and `paused_at: null`, and the agent's process running
   again (`ps` state `S`/`R`). The relay log reads `Task control: unpark <id>:
   sent.` then `Unparked …: its agent is running again.`
4. **Restart with a parked task.** Park again, then stop the relay (SIGTERM,
   Ctrl-C in its terminal, or `hivectl relay stop`). Expect `Dropped parked …:
   the relay is shutting down.` in the relay log and the agent's process gone,
   not left stopped. On the hive the task is **not** released on the
   disconnect: the issue claim stands to its `until=` and the lease to the
   `hold_deadline`, where the hub releases it as a hand-back (no failure, no
   cooldown). A relay that comes back has no memory of the task and asks for
   work like any other.
5. **Resume intake** on a relay you keep: `hivectl relay intake <name>
   --resume`. A restarted relay takes work again by itself; an intake request
   from the previous run is ignored because its pid no longer matches.

Evidence to keep: the two `hive.result/v1` objects, the task row before and
after each verb, the `ps` state of the agent's process at each step, the relay
log lines above, and the issue's claim comment before and after the restart.
`-o json` prints the result object on stdout and the one-line status summary
on stderr, so pipe stdout alone to `jq`.

## Recorded run: 2026-12-19

Relay and hivectl built from `v6` at 43d5eed66, headless `copilot` backend,
native (no container) on macOS, against the hosted v6 hive
`hosted-kubestellar-hive-ojv6`, which advertised `task_park_v1`,
`task_pause_v1` and `task_release_v1` with `pause_max_hold_s: 3600`. The relay
was launched by hand as instance `parksmoke` with the instance-directory layout
from the prerequisites. The task was `ct-hivecommons/buzzsaw-129-1797649998`
(hivecommons/buzzsaw#129), assigned at 03:13:20Z after seven `ready` rounds
answered `fix_pr_in_flight` (another relay on the same contributor identity
held rework; the hive serves rework before new work).

| Step | Time (UTC) | Result |
| --- | --- | --- |
| `relay intake parksmoke --stop` | 03:14:36 | `ok`, status `intake: {all: true}`; log `Intake: taking no new tasks, rework included, from every hive; a task already running continues.` |
| `relay task park` | 03:15:28 → 03:15:29 | `ok`, `changed: true`; task `state: parked`, `paused_at: 03:15:29.500Z`, `hold_deadline: 04:15:29.500Z`; relay `idle (no_work)`; agent pid in state `TN`; log `Parked hivecommons/buzzsaw#129 … Requesting work (trigger=task_parked)`; with intake stopped no second task arrived |
| `relay task unpark` | 03:16:21 → 03:16:25 | `ok`, `changed: true`; relay `working`, task `state: running`, `paused_at: null`, `task_control.state: unparked`; agent pid in state `SN`; log `Unparked hivecommons/buzzsaw#129: its agent is running again.`; the task's credential was refreshed on the next heartbeat |
| `relay task park` (again) | 03:17:58 → 03:17:59 | `ok`; `state: parked`, `hold_deadline: 04:17:59.565Z`; agent pid `TN` |
| SIGTERM to the relay | 03:18:01 | relay exited within 8 s; log `Dropped parked hivecommons/buzzsaw#129: the relay is shutting down.`; the agent pid was gone (thawed and killed, no orphaned stopped process) |
| hive after the stop | 03:18 → 03:21 | buzzsaw#129's claim comment unchanged: `🔒 Claimed by @clubanderson … until=2026-12-19T03:43:19Z`; no release on disconnect, as the parking contract says |
| hive, later | 03:41:55 | the claim was released by a manual owner release from the dashboard (`🔓 Claim by @clubanderson released (owner: …)`), 24 min after the relay exited and before the claim's `until`; nothing automatic released it in that window |

Both verbs returned inside the 15 s window (about 1 s for park, 4 s for
unpark). No hub or relay code change was needed. Two things worth knowing that
the run surfaced, both recorded in the prerequisites above: an interactive
(tmux-pane) relay cannot be used for this test, and a hand-launched relay needs
the instance-directory layout before `hivectl relay task` can address it.
