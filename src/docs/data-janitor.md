# /data janitor and Ceph usage report

Hosted hives keep their state on a CephFS RWX PVC mounted at `/data`. This page covers the two controls that bound it (hivecommons/hive#20927).

## The /data janitor

The janitor runs inside every hive (`pkg/datajanitor`). It is on by default, runs once at startup and every `interval_hours`, and logs one line per pass. It reclaims only these paths under `/data/agents/<agent>/`, and only when nothing inside them was written for the configured number of days:

| Class | Paths | Knob |
|---|---|---|
| Stale worktrees and clones | children of `worktrees/`, `clones/` | `worktree_max_age_days` |
| Caches, build output, tmp | `.cache`, `tmp`, `build`, `.npm/_cacache`, `go/pkg/mod/cache` | `cache_max_age_days` |
| Rotated logs and transcripts | `logs/`, `transcripts/` | `log_max_age_days` |
| Directories of agents that no longer exist | the whole agent dir | `orphan_max_age_days` |

It never touches config, credentials (`.claude`, `.config`, `.codex`, `.gemini`, `.ssh`), beads, or the knowledge store; it skips symlinks; and it keeps any path whose age or readability it cannot establish. Worktrees and clones with uncommitted or untracked changes, stash entries, or commits not on any remote are always kept, regardless of age; if git cannot be queried they are kept too.

### Knobs (`data.janitor` in hive.yaml)

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `true` | `false` turns the janitor off |
| `dry_run` | `false` | log and count what would be freed, delete nothing |
| `worktree_max_age_days` | 14 | |
| `cache_max_age_days` | 14 | |
| `log_max_age_days` | 14 | |
| `orphan_max_age_days` | 7 | only used once an agent-exists check is wired |
| `interval_hours` | 6 | scheduled pass period |
| `pvc_size_gib` | 0 | PVC capacity; 0 disables the size guard |
| `guard_percent` | 80 | usage that triggers an immediate pass and a warning |

Size guard: every 10 minutes the janitor samples `/data`; at or over `guard_percent` of `pvc_size_gib` it runs a pass immediately and logs a warning. `datajanitor.CurrentStatus()` holds the bytes and files freed and the current `/data` size and file count.

## Daily Ceph usage report

The read-only CephFS usage report is a separate CronJob in `src/deploy/vllm-d/ceph-usage-report/` (namespace `hive-ceph-report`). It maps each subvolume's `bytes_used` to the PV `claimRef`, and lists per-namespace usage, orphan subvolumes, and OSD and pool fill. Apply, configuration, notification and the opt-in empty-orphan delete are documented in its [README](../deploy/vllm-d/ceph-usage-report/README.md).
