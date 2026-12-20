# Data janitor

Every hive keeps its state on one persistent volume mounted at `/data`. On
hosted hives that volume is a CephFS RWX PVC (50 GiB). Two costs grow with it:

- **Bytes.** They fill the shared Ceph pool that other tenants also use.
- **File count.** On Kubernetes, CRI-O relabels the whole volume for SELinux before every new
  pod starts. With many files, the relabel times out under load
  (`context deadline exceeded ... stage container volume configuration`), and
  the pod does not start.

The data janitor (`src/pkg/datajanitor`,
[#20927](https://github.com/hivecommons/hive/issues/20927)) keeps `/data`
bounded without operator action. It is on by default.

## What it removes

Each run applies these rules. A rule only selects data the hive owns and can
regenerate. Its retention is measured from the newest write anywhere inside the
item, so an item still being written to is never selected.

| Rule | Selects | Default retention |
|---|---|---|
| `worktrees` | Linked git worktrees under `/data/home/*` and `/data/agents/*/*` clones. A worktree qualifies only when its branch is merged into `origin/HEAD` or its upstream branch was deleted (`[gone]`), it has no uncommitted work (no modified tracked files and no new untracked files; ignored build output does not count), and it is not locked or detached. Metadata for worktrees whose directory is already gone is cleared with `git worktree prune`. | 7 days |
| `caches` | Individual files (by their own age) in `/data/home/.cache/go-build`, `/data/home/.cache/pip`, `/data/home/.npm/_cacache` and `/data/home/go/pkg/mod/cache/download`, plus `extra_cache_dirs`. Also whole entries, removed only when nothing inside was written within the retention: uv's unpacked wheels and build dirs (`/data/home/.cache/uv/archive-v0/*`, `builds-v0/*`, which uv fetches again when missing), and old versions of the copilot CLI package cache (`/data/home/.cache/copilot/pkg/*/*`; the newest version is always kept). | 14 days (1 day in a guard-triggered run) |
| `tmp` | Files in `/data/tmp`, `/data/home/tmp` and `/data/home/.bob/tmp`, plus `extra_tmp_dirs`, and the empty directories they leave. | 3 days |
| `logs` | Rotated logs only (`*.log.N`, `*.gz`, or a date in the name) in `data.logs_dir` and `/data/agents/*/.bob/.bob-errors`. The file a process is writing to is never selected. The retention is never shorter than `governor.logging.max_age_days`. | 14 days |
| `transcripts` | CLI transcripts (`*.jsonl`) in `data.claude_sessions_dir`. The default matches the token scanners' 30-day window, so dashboard token history is not cut short. | 30 days |
| `orphan_agents` | Workspace directories under `/data/agents` of agents the operator removed: names in `removed_agents` (replicas such as `guide-2` count as `guide`) that are not configured again. An unrecognised name alone is never treated as an orphan. The orphan rule never sweeps interactive homes under `/data/home/agents`, which hold CLI credentials and memory; the caches rule does clean the listed caches inside them. | 14 days |
| `node_modules` | The `node_modules` directory of a project (clone or worktree under `/data/home/*`, `/data/agents/*` or `/data/agents/*/*`) that has a `package.json` and a lockfile, when nothing in the project outside `node_modules` and `.git/objects` was written within the retention. An install restores it. | 14 days |
| `codex_sessions` | Codex session logs (`*.jsonl`) under `/data/home/.codex/sessions` and `/data/agents/*/.codex/sessions`, plus the empty directories they leave. Only that subtree is carved out of the `.codex` protection: `auth.json`, `history.jsonl`, config and plugins are never selected. | 30 days |
| `idle_clones` | **Opt-in (off by default).** Whole per-agent clones at `/data/agents/*/<repo>` that are untouched for the retention, clean, have no unpushed commits or stashes, no linked worktrees and nothing named like a credential. Needs `idle_clone_retention_days` > 0. Never touches `/data/checkouts` or the protected paths. | off |
| `agent_node_modules` | Dependency and build trees inside a **configured** agent's home: `/data/agents/<name>/node_modules`, `node_modules` one project level down (`/data/agents/<name>/<project>/node_modules`), `/data/agents/<name>/web/.next` and `/data/agents/<name>/.cache`. Only when the agent has no live process (its tmux session is down and no kick is running) and nothing in the tree was written within the retention. The agent's own `src/`, the agent home itself, and any symlinked tree are never selected. An install rebuilds the tree on the next kick ([#22446](https://github.com/hivecommons/hive/issues/22446)). | 24 hours |

The `caches` rule also removes whole entries, once idle for the cache retention, from the
tool caches `.cache/ms-playwright/*` and `.cache/puppeteer/*/*` (the two newest are kept),
`.cache/node-gyp/*`, `.cache/yarn/*/*`, `.npm/_npx/*` and extracted Go modules
(`go/pkg/mod/**/<module>@<version>`). Go and the browser tools fetch them again when needed.
Module directories are read-only, so removal relies on the hive's privileged remover.

The `caches` rule also covers per-agent homes under `/data/home/agents/*`: files
in `.npm/_cacache` and `go/pkg/mod/cache/download`, and idle whole entries in
`.npm/_npx/*` and extracted Go modules. It does not remove uv-managed Python
installations, which virtual environments may still reference.
These cache rules require the janitor to traverse the homes. Agent-owned homes
with mode `0700` are inaccessible to the `dev` user, so their caches cannot be
cleaned by a janitor running as `dev`. A usage walk that encounters such a home
is marked partial.

The `agent_node_modules` rule is the one rule that depends on runtime state, so
it fails closed. Liveness comes from the manager through a callback
(`datajanitor.WithAgentBusy`); when that callback is absent — a test wiring, or
a boot path that did not install it — the rule selects nothing, and a
dependency tree stays large rather than being deleted under a working agent.
The rule also never treats a tombstoned agent as idle: that agent's whole
directory is the `orphan_agents` rule's, and the two do not overlap.

The same rule owns the shared sandbox venv cache
(`/data/cache/sandbox-venvs/<hash>`, see
[sandbox-isolation.md](sandbox-isolation.md#workspace-setup-before-the-agent)). One entry
is shared by every kick for the same repo+lockfile; its directory mtime is the last-use
stamp. An entry is selected when nothing has used it for the cache retention, or while the
cache is over `agent_sandbox.venv_cache.max_entries` or `max_bytes`, oldest first. An entry
a running kick has linked is never selected: the executor registers it in the same
liveness registry the workspace sweep consults ([#21499](https://github.com/hivecommons/hive/issues/21499)).

The janitor also runs the older session-state and agent-home prunes
(`src/pkg/sessionprune`) on the same schedule. Before this change those prunes
ran once at startup only, because their loop stopped as soon as it was wired.
They run in dry-run mode too: they predate the janitor and are not part of its
dry-run contract.

If the session prune logs `keeping sessions without unlink permission`, the
janitor could read the aged sessions but was not allowed to remove their
directories. The log names the session tree and its first error. The affected
sessions count as failed, keep their contents, and are retried on the next
pass; the janitor does not change ownership or permissions.

The hourly workspace sweep (`HIVE_WORKSPACE_CLEANUP_*`, `pkg/dashboard/workspace_cleanup.go`)
is separate and unchanged. It removes non-git scratch entries from agent
workspaces after 2 hours.

## What it never removes

Every selected path is checked against a protection list before removal. A path
is refused when it is, is inside, or contains any of these:

- `hive.yaml`, `config.env`, `/data/.hive`, `/data/agent-configs`
- credentials: `/data/secrets`, `/data/vaults`, the GitHub App key and user
  tokens, `/data/home/.claude/.credentials.json`, `/data/home/.claude.json`,
  `/data/home/.config`, `/data/home/.codex` (except the session `*.jsonl` logs in its `sessions` directory), `/data/home/.gemini`,
  `/data/home/.ssh`, `/data/home/.gitconfig`, `/data/home/.git-credentials`
- beads (`/data/beads`), the knowledge store (`/data/knowledge`), policies,
  skills, snapshots, contributors and hub (`/data/saas`) state
- anything in `extra_protected_paths`

Live user-session worktrees under `/data/session-sandbox` are skipped. They have
their own sweeper that knows which sessions are alive. Shared crux state beside
the agent workspaces (`/data/agents/sandbox`, `sandbox-runs`,
`sandbox-review-spools`, `gates`, `runs`, `signals`, `checkouts`) is protected.

Rules never follow symlinks. A rule root with a symlink anywhere below `/data`
is skipped. Only regular files and symlinks are selected, never sockets, FIFOs
or device files.

The orphan rule has two extra safety checks:

- It acts only on tombstoned agents (`removed_agents`). With none, it does
  nothing.
- It skips a whole root when it would remove more than
  `orphan_max_fraction_percent` of the agent directories there. A directory that
holds anything named like a credential (`auth.json`, `.credentials.json`,
`*.pem`, `*.key`) is never removed by the orphan rule.

Caches that are not listed stay. In particular `/data/home/.gemini` (settings and
CLI credentials, protected) and the Hugging Face cache are never swept by default:
model downloads are slow to redo and can be offline-only. Add a path to
`extra_cache_dirs` to opt in.

## Throttled deletion

Deleting on CephFS is a burst of unlinks against the metadata server (MDS),
which every tenant shares. After each `delete_batch_files` removed files (100)
the janitor sleeps `delete_pause_ms` (200 ms), about 500 files per second, so
even a run that prunes 100,000 files stays well below MDS saturation. A tree
removed in one call is repaid afterwards, so the average rate holds. Set
`delete_pause_ms: 0` to turn throttling off. Dry runs never pause.

## Size guard

Every `size_guard_check_minutes`, the janitor measures `/data`. On CephFS this
reads the `ceph.dir.rbytes` and `ceph.dir.rfiles` xattrs, which is two cheap
reads. On a dedicated local filesystem mounted at its root it uses statfs
(used blocks and inodes). On a shared host filesystem or a network mount
(NFS or SMB), it takes bytes from statfs but counts the `/data` tree with a
bounded walk, because statfs inodes describe the wider filesystem. A
bind-mounted subdirectory, such as a local-path volume, instead uses the walk
for both files and bytes: it sums allocated blocks of regular files, counting
hard-linked inodes once and excluding unallocated sparse ranges. Entry counts
still include each link and directory. statfs describes the backing disk rather
than the mounted subtree. The walk is bounded by 2,000,000
entries and a 20-second budget; `usage.partial` marks a lower bound, including
when entries cannot be read. If a shared or subdirectory tree cannot be
walked at all, the file guard is skipped and `usage.file_guard` reads
`filesystem shared; file guard not applicable`. If statfs fails, both
measurements come from a walk.

`usage.relabel_applies` is true for CephFS, network mounts, and a dedicated volume under
Kubernetes. Only then does the file-guard warning say that every pod start relabels each
file; elsewhere it says only that a large tree slows backups and scans. The
heartbeat carries the same flag, so the hub's fleet alert follows it too. For a
spoke too old to send it, the hub keeps the relabel wording.

The measurement source is reported as `usage.source`: `cephfs`, `statfs`,
`statfs+walk` or `walk`. statfs arithmetic saturates instead of wrapping, so an
export that reports an 8 EiB total gives a capacity that is merely huge rather
than a negative one.

Capacity comes from `capacity_bytes` if set, otherwise the CephFS subvolume
quota (`ceph.quota.max_bytes`), and failing that, statfs. For a bind-mounted
subdirectory statfs capacity is not used: without an override or quota, the
byte guard is not evaluated. Set `capacity_bytes` to enable it.

There are two limits. The guard trips when either is reached:

- **Bytes:** usage reaches `size_guard_percent` (80% by default) of capacity.
- **File count:** `/data` holds `size_guard_files` files or more (150,000 by
  default; `0` disables it; env `HIVE_DATA_JANITOR_SIZE_GUARD_FILES`). This is
  the limit that protects pod starts: the relabel walks every file, so a
  volume can be far from full by bytes and still be too big to start.

When the guard trips, it:

1. runs the janitor immediately in **emergency** mode, unless any run finished
   within `size_guard_cooldown_minutes`. Emergency mode shortens the cache
   retention to `emergency_cache_retention_days` (1 day). The other rules keep
   their retention. A hive that starts already over a guard runs its startup
   pass in emergency mode;
2. raises a yellow dashboard banner (`data-janitor-size-guard`) until usage
   falls back under both limits;
3. reports `guard_tripped` (with `guard_files` and `guard_reason`: `bytes`,
   `files` or `bytes+files`) to the hub in the heartbeat, which raises a
   `data-volume-full` warning in the hub's fleet alerts.

`/api/status` shows `usage.files_percent` (the file count as a share of
`size_guard_files`), `size_guard.threshold_files`, `size_guard.reason`, and
`last_run.emergency`.

When a file-guard run frees less than 1% of the excess, `size_guard.stuck`
is set and `size_guard.top_dirs` lists up to ten largest directories, with
paths relative to `/data` and at most three levels deep. The warning names the
first three. A rule name indicates coverage, not that every file is eligible:
retention and safety checks can keep files. Counts marked `partial` are lower
bounds. CephFS uses recursive directory statistics; elsewhere the diagnostic
walk uses the same entry and time limits as the usage count.

## Where to see it

`GET /api/status` has a `data_janitor` block:

```json
"data_janitor": {
  "enabled": true,
  "dry_run": false,
  "interval_seconds": 21600,
  "usage": {"bytes": 7340032000, "files": 412000, "capacity_bytes": 53687091200,
            "percent": 13.7, "source": "cephfs", "measured_at": "..."},
  "size_guard": {"threshold_percent": 80, "tripped": false},
  "last_run": {"trigger": "schedule", "freed_bytes": 1048576000, "freed_files": 52000,
               "freed_dirs": 900, "failed": 0, "pruned_repos": 1,
               "rules": {"caches": {"selected": 50000, "removed": 50000, "freed_bytes": 900000000,
                                    "freed_files": 50000, "examples": ["..."]}}},
  "runs": 4,
  "total_freed_bytes": 2147483648,
  "total_freed_files": 104000
}
```

Each run that frees something logs one `data janitor run complete` line with
the same totals. A refused candidate logs `data janitor: refused candidate`
with the reason.

When removals fail, the run logs one `data janitor: removals failed` warning per
rule, and `last_run.rules.<rule>.last_error` holds the most recent error.

## Configuration

All keys live under `data.janitor` in `hive.yaml`. Each one is optional, and a
retention of `0` turns that rule off.

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `true` | Run the janitor. Env `HIVE_DATA_JANITOR_ENABLED` overrides. |
| `dry_run` | `false` | Select and report without deleting. Env `HIVE_DATA_JANITOR_DRY_RUN` overrides. |
| `interval_minutes` | `360` | Time between scheduled runs. |
| `worktree_retention_days` | `7` | See `worktrees`. |
| `cache_retention_days` | `14` | See `caches`. |
| `tmp_retention_days` | `3` | See `tmp`. |
| `log_retention_days` | `14` | See `logs`. |
| `transcript_retention_days` | `30` | See `transcripts`. |
| `orphan_agent_retention_days` | `14` | See `orphan_agents`. |
| `node_modules_retention_days` | `14` | See `node_modules`. `0` disables. |
| `codex_session_retention_days` | `30` | See `codex_sessions`. `0` disables. |
| `idle_clone_retention_days` | `0` | See `idle_clones`. `0` (default) disables. |
| `agent_node_modules_retention_h` | `24` | See `agent_node_modules`. Hours, not days, because the tree regrows on the next kick. `0` disables. |
| `orphan_max_fraction_percent` | `50` | Maximum share of one root's agent directories the orphan rule may remove in one run. |
| `size_guard_percent` | `80` | Fill level that triggers an immediate run and the warnings. `0` disables the guard. |
| `size_guard_files` | `150000` | File count that trips the guard. `0` disables it. Env `HIVE_DATA_JANITOR_SIZE_GUARD_FILES` overrides. |
| `emergency_cache_retention_days` | `1` | Cache retention in a guard-triggered run (used when shorter than `cache_retention_days`). |
| `delete_batch_files` | `100` | Removed files between pauses. Env `HIVE_DATA_JANITOR_DELETE_BATCH_FILES` overrides. |
| `delete_pause_ms` | `200` | Pause between batches. `0` disables throttling. Env `HIVE_DATA_JANITOR_DELETE_PAUSE_MS` overrides. |
| `size_guard_check_minutes` | `15` | How often the guard measures `/data`. |
| `size_guard_cooldown_minutes` | `60` | Minimum time between guard-triggered runs. |
| `capacity_bytes` | `0` | Capacity override. `0` reads the CephFS quota, then statfs (not for a bind-mounted subdirectory; set an override there to enable the byte guard). |
| `extra_cache_dirs` | `[]` | Extra cache trees, trimmed file by file. |
| `extra_tmp_dirs` | `[]` | Extra scratch trees. |
| `extra_protected_paths` | `[]` | Extra paths that are never removed. |

To try the janitor safely on a hive, set `HIVE_DATA_JANITOR_DRY_RUN=true`, wait
for a run (one runs at startup), and read `data_janitor.last_run` on
`/api/status`.

## Hub: slots and deprovision

The hub handles the volumes of pool slots and deleted hives
(`src/pkg/hub/storage_hygiene.go`):

- **Deprovision frees the volume.** Before it deletes the namespace of a
  dynamic-storage hive, the hub sets the bound PV's reclaim policy to `Delete`
  (only when that PV's `claimRef` is this hive's `hive-data` claim) and
  deletes the PVC. This also applies when an owner deletes their own hive. Without that step, a `Retain` storage class
  would keep the CephFS subvolume, and its bytes, after the hive is gone.
- **Stale unclaimed slots are reported.** An unclaimed slot whose reported
  `/data` (measured within `HIVE_HUB_SLOT_DATA_MAX_AGE`, 6h) is over `HIVE_HUB_SLOT_DATA_STALE_BYTES` (2 GiB) raises a
  `slot-data-stale` info alert.
- **Idle stale slots are reset.** Once such a slot has sat unclaimed for
  `HIVE_HUB_SLOT_RESET_MIN_IDLE` (24h), the hourly lane marks it `resetting`
  (which the claim paths never pick), waits a few seconds, re-reads it, and
  only if it is still `resetting` removes its record and deprovisions it,
  which deletes its PVC. A claim that raced the mark wins, and the reset backs
  off. The pool replenisher then seeds a
  fresh slot with a clean volume. At most `HIVE_HUB_SLOT_RESETS_PER_RUN` (1)
  slots are reset per cluster per pass. Set
  `HIVE_HUB_SLOT_STORAGE_RESET_ENABLED=false` to report without resetting.

A slot qualifies only when it meets every one of these conditions: status
`available`, owned by a hub admin, org prefixed `available-`, no vanity URL,
and no claim in flight. Customer hives are never reset automatically.
