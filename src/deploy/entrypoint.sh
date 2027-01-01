#!/bin/sh
set -e

export TZ="${TZ:-America/New_York}"
export HIVE_API_PORT="${HIVE_API_PORT:-3002}"
export HIVE_PROXY_PORT="${HIVE_PROXY_PORT:-3001}"
export HIVE_STATIC_DIR="${HIVE_STATIC_DIR:-/opt/hive/proxy/public}"

# Packet mark (fwmark / SO_MARK) used to exempt the MITM proxy's OWN upstream
# :443 dials from the forced-egress redirect, so its traffic is not looped back
# into itself. This is the SINGLE SOURCE OF TRUTH: it is exported here (in both
# the root and the re-exec'd dev pass) so the iptables `-m mark --mark` exemption
# below and the Go proxy (which reads HIVE_PROXY_EGRESS_MARK, defaulting to this
# same 0x1112) stay in lockstep. Unlike `-m owner --uid-owner`, a packet mark
# needs no xt_owner kernel module, so the exemption works on BOTH OKE and
# OpenShift/OVN (where xt_owner is absent). Value is arbitrary but must match the
# Go default (proxy.defaultProxyEgressMark).
export HIVE_PROXY_EGRESS_MARK="${HIVE_PROXY_EGRESS_MARK:-0x1112}"

# Distinct preflight exit code (#3760 follow-up) for the "refusing to start
# because CAP_NET_ADMIN is missing" case, so an operator or orchestrator can
# tell it apart from every other startup failure in this script (bad config,
# missing iptables binary, netfilter lock contention — all still plain `exit
# 1`) from the exit code alone, without parsing the log. 77 is sysexits.h's
# EX_NOPERM ("permission denied"), the closest standard-adjacent match for
# "the container was not granted a capability it needs" — chosen over a
# script-local number so it means the same thing to anyone who already knows
# sysexits.h. See the FATAL branch below and src/docs/net-admin-requirement.md.
#
# The SAME code is reused (#6003) for the sibling preflight failure "the node's
# kernel does not provide a netfilter extension the forced-egress ruleset needs"
# (xt_owner / xt_REDIRECT). It is the same class of problem from the operator's
# side: the container was granted everything the manifest can grant, and the
# host still cannot supply what the egress gate requires, so the environment -
# not the image or the config - has to change. Both cases exit 77 with a FATAL
# line naming exactly what is missing.
EXIT_NET_ADMIN_REQUIRED=77

# ── Config backup/restore across container recreation ─────────────────
# When Watchtower recreates the container (pull new image, stop old, start
# new), the Go binary's config.Save() may write an empty/default config to
# the bind-mounted hive.yaml during shutdown or early startup, wiping the
# host file. /data/ is a Docker named volume that persists across container
# recreations, so we keep a rolling backup there.
#
# In Kubernetes, the ConfigMap is the source of truth — admins update it to
# change settings like acmm_level, is_public, etc. The PVC copy is only
# used for disaster recovery if the ConfigMap volume is missing or empty.
#
# In Docker/LXC there is no ConfigMap and no overlay: the PVC copy IS the
# boot-time source of truth, restored over the config path (or read directly
# when that path is read-only) on every boot. See the Docker branch below.
#
# ── Naming: hive.yaml.runtime, formerly hive.yaml.bak ─────────────────
# The old .bak name implied "the restorable backup", which is only half
# true and cost real debugging time: on K8s it is a post-merge SNAPSHOT
# written after the merge, while on Docker/LXC it is a live boot INPUT.
# ".runtime" is honest for both — it is the runtime config as this hive
# last had it.
#
# MIGRATION (one release): ~51 live hives have only the old-named file on
# their PVC. We WRITE the new name and READ the old one when the new is
# absent. We deliberately do NOT rename on the PVC: on Docker/LXC that
# file is the only copy of the live config, and mutating it at boot risks
# losing owner customisations with no warning. The old name is picked up
# read-only until the first save writes the new one, after which both
# exist and the new one wins. Once the new name is the boot source, every
# clean boot refreshes the old name from it (#17862) so the fallback is
# never months stale; see hive_refresh_legacy_fallback.
HIVE_CONFIG_PATH="${HIVE_CONFIG:-/etc/hive/hive.yaml}"
HIVE_CONFIG_RUNTIME="/data/hive.yaml.runtime"
HIVE_CONFIG_RUNTIME_LEGACY="/data/hive.yaml.bak"

# The uid/gid the hive process actually runs as after the privilege drop
# further down (setpriv/gosu to dev). 0600 is an OWNER-only mode, so every
# hardened config copy has to be owned by THIS user or the owner of the file
# is not the reader of the file — see hive_harden_runtime_config.
HIVE_RUNTIME_USER="dev"
HIVE_RUNTIME_GROUP="node"

# UID-isolation ownership migrations are deliberately versioned separately
# from the image. Keying the marker to every image SHA would turn every edge
# rollout back into an O(size of PVC) walk; bump this only when the ownership
# contract itself changes and an existing tree needs another full pass.
HIVE_UID_ISOLATION_REVISION="2"
HIVE_UID_MAP_PERSISTED="${HIVE_UID_MAP_PERSISTED:-/data/.hive/uid-map.json}"
HIVE_UID_MAP_RUNTIME="${HIVE_UID_MAP_RUNTIME:-/var/run/hive/uid-map.json}"
HIVE_UID_ISOLATION_MARKER_DIR="${HIVE_UID_ISOLATION_MARKER_DIR:-/data/.hive/uid-isolation}"
export HIVE_UID_ISOLATION_REVISION HIVE_UID_ISOLATION_MARKER_DIR HIVE_UID_MAP_PERSISTED HIVE_UID_MAP_RUNTIME

# hive_agent_name_reserved <name> succeeds when hive-<name> is a system user or
# group of the image, so provisioning that agent would add it to, or renumber,
# an identity that is not its own (#21648, #21649):
#   launch      hive-launch gates the setuid-root su-exec helper (Dockerfile)
#   transcribe  hive-transcribe is the isolated audio decoder user (Dockerfile)
# Keep in sync with reservedAgentNames in src/pkg/config/reserved_agent_names.go.
hive_agent_name_reserved() {
  case "$1" in
    launch|transcribe) return 0 ;;
  esac
  return 1
}

hive_uid_isolation_marker_path() {
  echo "${HIVE_UID_ISOLATION_MARKER_DIR}/agent-$1.ready"
}

hive_uid_isolation_marker_matches() {
  [ -f "$1" ] && [ "$(cat "$1" 2>/dev/null || true)" = "$2" ]
}

hive_publish_uid_isolation_marker() {
  _marker_path="$1"
  _marker_value="$2"
  _marker_tmp="${_marker_path}.tmp.$$"
  if printf '%s\n' "$_marker_value" > "$_marker_tmp" 2>/dev/null \
     && chmod 0644 "$_marker_tmp" 2>/dev/null \
     && mv -f "$_marker_tmp" "$_marker_path" 2>/dev/null; then
    return 0
  fi
  rm -f "$_marker_tmp" 2>/dev/null || true
  echo "[entrypoint] WARN: could not publish UID-isolation marker $_marker_path; the affected agent will remain held rather than enter a partially migrated tree"
  return 1
}

# Run every operation whose cost scales with persistent-volume size outside
# PID 1's startup path. The Go server can therefore bind :3002 and satisfy the
# startup probe while a version flip repairs a months-old NFS tree. The UID map
# tells the Go manager which protected markers to await before launching each
# agent, so making the walk asynchronous does not create a partially-isolated
# execution window.
hive_run_uid_isolation_migration() {
  _home_marker="${HIVE_UID_ISOLATION_MARKER_DIR}/home.ready"

  if [ "${HIVE_HOME_MIGRATION_NEEDED:-false}" = "true" ]; then
    echo "[entrypoint] UID isolation: repairing shared home in background"
    chown -R dev:node /data/home/.claude /data/home/.codex /data/home/.gemini /data/home/.bob 2>/dev/null \
      || echo "[entrypoint] WARN: shared-home chown was incomplete; continuing with the existing fail-open permission policy"
    if [ "${HIVE_HOME_MODE_REPAIR_NEEDED:-false}" = "true" ]; then
      chmod -R g+rwX /data/home 2>/dev/null \
        || echo "[entrypoint] WARN: chmod -R g+rwX /data/home failed — is CAP_FOWNER in the pod's capabilities.add? Continuing; agents may hit EACCES under /data/home"
      # The shared Claude settings.json stays hive-owned and not group-writable (#17059).
      [ -L /data/home/.claude/settings.json ] || chmod go-w /data/home/.claude/settings.json 2>/dev/null || true
      find /data/home -type d -exec chmod g+s {} + 2>/dev/null \
        || echo "[entrypoint] WARN: chmod g+s on /data/home dirs failed — is CAP_FOWNER/CAP_FSETID in the pod's capabilities.add? Continuing"
    fi
    # A marker records that the best-effort pass COMPLETED, matching the old
    # fail-open behaviour when chown/chmod encounter an NFS race. A command
    # failure is still logged above; withholding the marker forever would turn
    # a recoverable permissions warning into a fleet-wide agent outage.
    hive_publish_uid_isolation_marker "$_home_marker" "$HIVE_UID_ISOLATION_REVISION" || true
    echo "[entrypoint] UID isolation: shared-home pass complete"
  fi

  printf '%s\n' "$AGENT_UID_LINES" | while IFS="$(printf '\t')" read -r _agent_name _agent_uid; do
    [ -n "$_agent_name" ] || continue
    hive_agent_name_reserved "$_agent_name" && continue
    _agent_data_root="${HIVE_DATA_ROOT:-/data}"
    _agent_dir="${_agent_data_root}/agents/${_agent_name}"
    _agent_marker="$(hive_uid_isolation_marker_path "$_agent_uid")"
    _agent_expected="${HIVE_UID_ISOLATION_REVISION}:${_agent_uid}"
    _agent_owner="$(stat -c '%u' "$_agent_dir" 2>/dev/null || echo 0)"
    _agent_group="$(stat -c '%G' "$_agent_dir" 2>/dev/null || true)"

    # #20162: the group is part of "current". A kubelet fsGroup re-group
    # (OnRootMismatch) can put the pod fsGroup gid on the whole PVC after the
    # marker was written; setgid agent dirs then hand that gid to every clone.
    if hive_uid_isolation_marker_matches "$_agent_marker" "$_agent_expected" \
       && [ "$_agent_owner" = "$_agent_uid" ] && [ "$_agent_group" = node ]; then
      echo "[entrypoint] UID isolation: ${_agent_name} already current — skipping"
    else
      echo "[entrypoint] UID isolation: repairing ${_agent_name} (uid ${_agent_uid}) in background"
      hive_reown_agent_paths_if_needed "$_agent_name" "$_agent_uid"
      if [ -d "$_agent_dir" ] && ! [ -L "$_agent_dir" ]; then
        chmod g+rwX "$_agent_dir" 2>/dev/null || true
      fi
      # #20162: put agent trees back in group node (the layout the re-own,
      # useradd -g node and forgejwt assume). The synchronous re-own selects
      # by uid only (kept off the startup path), so entries that kept the
      # right uid but took the fsGroup gid are regrouped here. `chgrp -h`
      # never follows a link, matching the re-own; modes are left untouched.
      # The agent dir's OWN group is part of the "already current" test above,
      # so it is regrouped LAST and only once everything beneath it (and the
      # agent's home) regrouped cleanly: a partial pass leaves it off node and
      # the next boot re-walks instead of trusting the published marker.
      _agent_home_dir="${_agent_data_root}/home/agents/${_agent_name}"
      _agent_regroup_ok=true
      if [ -d "$_agent_home_dir" ] && ! [ -L "$_agent_home_dir" ]; then
        find "$_agent_home_dir" -xdev \! -group node -exec chgrp -h node {} + 2>/dev/null \
          || _agent_regroup_ok=false
      fi
      if [ -d "$_agent_dir" ] && ! [ -L "$_agent_dir" ]; then
        find "$_agent_dir" -xdev -mindepth 1 \! -group node -exec chgrp -h node {} + 2>/dev/null \
          || _agent_regroup_ok=false
        if [ "$_agent_regroup_ok" = true ] && [ "$(stat -c '%G' "$_agent_dir" 2>/dev/null)" != node ]; then
          chgrp -h node "$_agent_dir" 2>/dev/null || _agent_regroup_ok=false
        fi
      fi
      [ "$_agent_regroup_ok" = true ] \
        || echo "[entrypoint] WARN: regroup of ${_agent_name} to node was incomplete; ${_agent_dir} keeps its group so the next boot retries"
      hive_publish_uid_isolation_marker "$_agent_marker" "$_agent_expected" || true
      echo "[entrypoint] UID isolation: ${_agent_name} pass complete"
    fi
  done
}

hive_start_uid_isolation_migration() {
  hive_run_uid_isolation_migration &
  echo "[entrypoint] UID-isolation migration running in background (PID $!)"
}

# Build the stable per-agent UID allocation. The persisted map on /data is the
# source of truth across image upgrades; /var/run receives a runtime copy for
# the proxy and Go manager. On the first boot after this logic lands, existing
# PVC ownership is adopted before allocating any new UID, so an already-shifted
# fleet becomes self-consistent without a full-volume chown.
hive_build_uid_map() {
  python3 - <<'PY'
import json
import os
import subprocess

base = int(os.environ.get('HIVE_UID_BASE', '2001'))
proxy_uid = int(os.environ.get('PROXY_UID', '1001'))
persisted_path = os.environ.get('HIVE_UID_MAP_PERSISTED', '/data/.hive/uid-map.json')
runtime_path = os.environ.get('HIVE_UID_MAP_RUNTIME', '/var/run/hive/uid-map.json')
data_root = os.environ.get('HIVE_DATA_ROOT', '/data').rstrip('/') or '/data'
names = sorted({n.strip() for n in os.environ.get('AGENT_NAMES', '').splitlines() if n.strip()})


def load_map(path):
    try:
        with open(path) as f:
            raw = json.load(f) or {}
    except FileNotFoundError:
        return None
    except (ValueError, OSError) as e:
        # A 0-byte or truncated map (seen fleet-wide after node crashes on
        # cephfs-backed /data) must not abort UID isolation for every later
        # boot; treat it as absent so UIDs are recovered from dir ownership.
        print('[entrypoint] WARN: persisted UID map %s unreadable (%s); rebuilding' % (path, e), file=os.sys.stderr)
        return None
    if not isinstance(raw, dict):
        print('[entrypoint] WARN: persisted UID map %s is not an object; rebuilding' % path, file=os.sys.stderr)
        return None
    agents = {}
    for name, uid in (raw.get('agents') or {}).items():
        try:
            agents[str(name)] = int(uid)
        except (TypeError, ValueError):
            pass
    raw['agents'] = agents
    return raw


def stat_uid(path):
    try:
        out = subprocess.check_output(['stat', '-c', '%u', path], stderr=subprocess.DEVNULL, text=True)
        return int(out.strip())
    except Exception:
        return None

uid_map = load_map(persisted_path)
observed_uids = []
if uid_map is None:
    uid_map = {'agents': {}}
    candidates = {}
    counts = {}
    for name in names:
        for root in ('home/agents', 'agents', 'beads'):
            uid = stat_uid(f'{data_root}/{root}/{name}')
            if uid is not None and uid >= base:
                candidates[name] = uid
                observed_uids.append(uid)
                counts[uid] = counts.get(uid, 0) + 1
                break
    for name, uid in candidates.items():
        if counts.get(uid) == 1:
            uid_map['agents'][name] = uid

agents = uid_map.setdefault('agents', {})
max_uid = base - 1
for uid in agents.values():
    try:
        uid = int(uid)
    except (TypeError, ValueError):
        continue
    if uid > max_uid:
        max_uid = uid
for uid in observed_uids:
    if uid > max_uid:
        max_uid = uid
for name in names:
    if name not in agents:
        max_uid += 1
        agents[name] = max_uid

uid_map['agents'] = {name: int(uid) for name, uid in agents.items()}
uid_map['proxy_uid'] = proxy_uid
uid_map['base_uid'] = base
uid_map['iptables_active'] = False
uid_map['isolation_marker_dir'] = os.environ['HIVE_UID_ISOLATION_MARKER_DIR']
uid_map['isolation_revision'] = os.environ['HIVE_UID_ISOLATION_REVISION']

for path in (persisted_path, runtime_path):
    directory = os.path.dirname(path)
    if directory:
        os.makedirs(directory, exist_ok=True)
    tmp = f'{path}.tmp.{os.getpid()}'
    with open(tmp, 'w') as f:
        json.dump(uid_map, f, indent=2)
        f.write('\n')
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)

print('[entrypoint] UID map written to %s and %s' % (persisted_path, runtime_path), file=os.sys.stderr)
for name in names:
    print('%s\t%s' % (name, uid_map['agents'][name]))
PY
}

# hive_reown_marker_path <path> prints the per-tree completion marker for the
# incremental re-own below (#9692). Markers live under /data/.hive (dev:node
# 0700), NOT inside the agent's own tree: an agent owns its home, so a marker
# there could be forged by the very uid it vouches for. The path is flattened
# into a single file name; agent names never contain "/", so two trees cannot
# map to one marker.
hive_reown_marker_path() {
  _reown_marker_dir="${HIVE_REOWN_MARKER_DIR:-${HIVE_DATA_ROOT:-/data}/.hive/reown}"
  _reown_marker_key="$(printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_')"
  echo "${_reown_marker_dir}/${_reown_marker_key}.done"
}

# hive_reown_path_if_needed <path> <uid> gives every entry under <path> to
# <uid>:node, and runs on PID 1's startup path before the server binds.
#
# #9692: this used to be a synchronous `chown -R` of the whole tree whenever
# the top-level owner differed. On the first boot of the per-agent-UID build a
# large agent home outlasted the hosted spoke's startup probe, kubelet killed
# the container mid-walk, and the next boot started the whole tree over, so a
# spoke could crash-loop on its own migration. It is now:
#
#   - incremental: `find \! -uid` selects only entries NOT already owned by
#     <uid>, so a restarted pod resumes where it was killed instead of
#     re-chowning what it already did. It deliberately ignores the group: this
#     runs on PID 1's synchronous startup path, and a kubelet fsGroup re-group
#     (#20162) moves every entry of every tree, so a group predicate here would
#     re-walk all of them before the server binds. The background UID
#     isolation worker regroups those entries to node instead;
#   - skipped once complete: a marker recording <uid> is written only after a
#     walk finishes with no error. A later boot whose marker matches AND whose
#     top-level entry is still owned by <uid> costs one stat;
#   - post-order (-depth): the top-level entry is changed last, so it still
#     reads as the old owner until every entry below it has been handed over.
#
# Symlinks: `chown -R` without -H/-L changes a symlink itself and never follows
# it (coreutils forces --no-dereference under -R -P). find's default -P plus
# `chown -h` is the same contract, so this cannot be steered through a link an
# agent planted in its own home.
#
# Killed at any point: entries already chowned stay chowned, the marker is not
# yet written (or is written atomically via rename), so the next boot walks
# again and only touches what is left.
hive_reown_path_if_needed() {
  _reown_path="$1"
  _reown_uid="$2"
  [ -e "$_reown_path" ] || return 0
  _reown_owner="$(stat -c '%u' "$_reown_path" 2>/dev/null || echo 0)"
  _reown_marker="$(hive_reown_marker_path "$_reown_path")"
  if [ "$_reown_owner" = "$_reown_uid" ] && [ -f "$_reown_marker" ] \
     && [ "$(cat "$_reown_marker" 2>/dev/null || true)" = "$_reown_uid" ]; then
    return 0
  fi

  _reown_marker_parent="$(dirname "$_reown_marker")"
  mkdir -p "$_reown_marker_parent" 2>/dev/null || true
  chmod 0700 "$_reown_marker_parent" 2>/dev/null || true
  # The changed-entry list only feeds the progress count. If it cannot be
  # created the walk must still run, so fall back to /dev/null rather than
  # letting a failed redirect skip the chown.
  _reown_list="$(mktemp "${_reown_marker}.changed.XXXXXX" 2>/dev/null || echo /dev/null)"
  _reown_start="$(date +%s)"
  _reown_ok=0
  if find "$_reown_path" -depth \! -uid "$_reown_uid" \
       -exec chown -h "${_reown_uid}:node" {} + -print > "$_reown_list" 2>/dev/null; then
    _reown_ok=1
  fi
  _reown_elapsed=$(( $(date +%s) - _reown_start ))
  if [ "$_reown_list" = /dev/null ]; then
    _reown_changed="?"
  else
    _reown_changed="$(wc -l < "$_reown_list" 2>/dev/null | tr -d ' ' || true)"
    rm -f "$_reown_list" 2>/dev/null || true
  fi
  [ -n "$_reown_changed" ] || _reown_changed="?"

  if [ "$_reown_ok" != 1 ]; then
    echo "[entrypoint] WARN: re-own of ${_reown_path} to ${_reown_uid} incomplete (${_reown_changed} entries attempted, ${_reown_elapsed}s); the next boot resumes with only the entries still mis-owned"
    return 0
  fi

  _reown_marker_tmp="$(mktemp "${_reown_marker}.tmp.XXXXXX" 2>/dev/null || true)"
  if [ -n "$_reown_marker_tmp" ] \
     && printf '%s\n' "$_reown_uid" > "$_reown_marker_tmp" 2>/dev/null \
     && mv -f "$_reown_marker_tmp" "$_reown_marker" 2>/dev/null; then
    :
  else
    [ -z "$_reown_marker_tmp" ] || rm -f "$_reown_marker_tmp" 2>/dev/null || true
    echo "[entrypoint] WARN: could not record re-own marker ${_reown_marker}; the next boot re-walks ${_reown_path} (cheap: nothing left to change)"
  fi

  if [ "$_reown_owner" != "$_reown_uid" ] || [ "$_reown_changed" != 0 ]; then
    echo "[entrypoint] re-owned ${_reown_path} ${_reown_owner}→${_reown_uid} (${_reown_changed} entries changed, ${_reown_elapsed}s)"
  else
    echo "[entrypoint] re-own: ${_reown_path} already owned by ${_reown_uid} (0 entries changed, ${_reown_elapsed}s)"
  fi
}

hive_reown_agent_paths_if_needed() {
  _reown_agent="$1"
  _reown_uid="$2"
  _reown_data_root="${HIVE_DATA_ROOT:-/data}"
  hive_reown_path_if_needed "${_reown_data_root}/home/agents/${_reown_agent}" "$_reown_uid"
  hive_reown_path_if_needed "${_reown_data_root}/beads/${_reown_agent}" "$_reown_uid"
  hive_reown_path_if_needed "${_reown_data_root}/agents/${_reown_agent}" "$_reown_uid"
}

hive_reown_agent_token_caches_if_needed() {
  _token_agent="$1"
  _token_group="$2"
  _token_root="${HIVE_AGENT_TOKEN_ROOT:-/var/run/hive-metrics/agent-tokens}"
  _token_expected="$(id -u dev 2>/dev/null || echo 1001):${_token_group}"
  for _token_path in "$_token_root/gh-token-${_token_agent}.cache" \
    "$_token_root/gh-token-${_token_agent}.cache".* \
    "$_token_root/gh-token-${_token_agent}"-[0-9]*.cache; do
    [ -e "$_token_path" ] || continue
    _token_owner="$(stat -c '%u:%G' "$_token_path" 2>/dev/null || echo 0:unknown)"
    if [ "$_token_owner" != "$_token_expected" ]; then
      chown "dev:${_token_group}" "$_token_path" 2>/dev/null || true
      chmod 640 "$_token_path" 2>/dev/null || true
      echo "[entrypoint] re-owned ${_token_path} ${_token_owner}→${_token_expected}"
    fi
  done
}

hive_ensure_agent_user() {
  _agent_name="$1"
  _agent_uid="$2"
  _agent_user="hive-${_agent_name}"
  _uid_owner="$(getent passwd "$_agent_uid" 2>/dev/null | awk -F: '{print $1}')"
  if [ -n "$_uid_owner" ] && [ "$_uid_owner" != "$_agent_user" ]; then
    case "$_uid_owner" in
      hive-*) userdel "$_uid_owner" 2>/dev/null || true ;;
    esac
  fi
  if id "$_agent_user" >/dev/null 2>&1; then
    _current_uid="$(id -u "$_agent_user" 2>/dev/null || echo 0)"
    if [ "$_current_uid" != "$_agent_uid" ]; then
      usermod -u "$_agent_uid" -g node -d /data/home -s /bin/bash "$_agent_user" 2>/dev/null \
        || { userdel "$_agent_user" 2>/dev/null || true; useradd --system -u "$_agent_uid" -g node -d /data/home -M -s /bin/bash "$_agent_user" 2>/dev/null || true; }
    fi
  else
    useradd --system -u "$_agent_uid" -g node -d /data/home -M -s /bin/bash "$_agent_user" 2>/dev/null || true
  fi
}

# hive_collect_agent_names <config> prints, one per line and sorted, every agent
# name that needs a per-agent user, private token group and token cache file:
# the config's agents (map keys or list items), the copies its `replicas:`
# settings create, and, when an ACMM level is in force, the ACMM pack agents.
#
# ACMM packs (#16803): the runtime applies a pack at boot from the config's
# acmm_level, the level persisted in /data/hive-state.json, or HIVE_LEVEL
# (planACMMBoot), and the pack apply creates agents such as strategist that
# need not be in the config yet. Keying the pack lookup on HIVE_LEVEL alone
# left those agents without a pre-created token cache whenever the level came
# from the config or persisted state, so their scoped token was unreadable.
#
# Replicas (#13166): config.ExpandAgentReplicas derives <agent>-2 ..
# <agent>-N in memory and MarshalYAML strips them on save, so they never
# appear as keys here. Without listing them, a replica gets no user, group or
# pre-created token file: the manager runs it as a bare <uid>:<gid> and the
# token write creates the cache dev:node 0600, which the replica cannot read,
# so every gh call is blocked with token_cache_unavailable. The naming and the
# 2..fleet-replica-cap (max_agent_replicas, default 5) bound mirror
# config.replicaAgentName and ExpandAgentReplicas; an out-of-range count is
# left for config validation to reject and expands to nothing here.
#
# Review heads (#13542): agents.<base>.review_heads derives
# <base>-<alias>-<n> per head and replica the same way, with alias the head's
# `alias` or a slug of <backend>-<model>. head_names mirrors
# config.ReviewHeadAgentName / reviewHeadSlug / ReviewHead.EffectiveAlias.
#
# Reviewer autoscale (#14685) and scanner autoscale (#21236) grow a lane's
# base agent with replicas at runtime, so those names are pre-created here
# too. autoscale_lane mirrors config.ReviewerAutoscaleAgent (the configured
# agent, else the first name-sorted enabled role:reviewer agent, else
# review.reviewer_agents[0]); scanner_autoscale_lane mirrors
# config.ScannerAutoscaleAgent.
#
# Both lanes are provisioned up to the fleet replica cap (max_agent_replicas,
# default 5) whether or not autoscale is enabled at boot, and whatever `max`
# says (#21682). The Settings switch,
# PUT /api/config/scanner and the admin MCP can turn autoscale on and raise
# `max` without a restart (#21297, #21375), and only this script, running as
# root at container start, can create the replicas' identities. Gating on the
# boot-time `enabled` left a lane turned on later with no user, group or
# token file, so its replicas hit token_cache_unavailable on every gh call.
# A name a lane never reaches costs an idle user, group, empty agent dir and
# empty token cache; no token is written until that agent launches.
hive_collect_agent_names() {
  HIVE_COLLECT_CONFIG="$1" python3 - <<'PY'
import glob, json, os, yaml

DEFAULT_MAX_REPLICAS = 5  # config.DefaultMaxAgentReplicas
MAX_REPLICAS = DEFAULT_MAX_REPLICAS  # config.MaxAgentReplicasCap: raised below from the config's max_agent_replicas

def replica_names(name, spec, floor=0):
    if not isinstance(spec, dict):
        return []
    try:
        n = int(spec.get('replicas') or 0)
    except (TypeError, ValueError):
        return []
    n = max(n, floor)
    if n < 2 or n > MAX_REPLICAS:
        return []
    return ['%s-%d' % (name, i) for i in range(2, n + 1)]

def scanner_autoscale_lane(cfg, agent_specs):
    # #21236: mirror config.ScannerAutoscaleAgent. #21682: no gate on
    # `enabled` and the cap is always the fleet replica cap (see above).
    mx = MAX_REPLICAS
    if 'scanner' in agent_specs:
        return 'scanner', mx
    for name in sorted(agent_specs):
        spec = agent_specs[name]
        if isinstance(spec, dict) and spec.get('enabled', True) is not False and str(spec.get('role') or '').strip().lower() == 'scanner':
            return name, mx
    return None, 0

def autoscale_lane(cfg, agent_specs):
    review = cfg.get('review') if isinstance(cfg.get('review'), dict) else {}
    reviewers = review.get('reviewers') if isinstance(review.get('reviewers'), dict) else {}
    auto = reviewers.get('autoscale') if isinstance(reviewers.get('autoscale'), dict) else {}
    # #21682: no gate on `enabled` and the cap is always the fleet replica cap.
    mx = MAX_REPLICAS
    lane = str(auto.get('agent') or '').strip()
    if lane:
        return (lane if lane in agent_specs else None), mx
    for name in sorted(agent_specs):
        spec = agent_specs[name]
        if isinstance(spec, dict) and spec.get('enabled', True) is not False and str(spec.get('role') or '').strip().lower() == 'reviewer':
            return name, mx
    for name in review.get('reviewer_agents') or []:
        if name in agent_specs:
            return name, mx
    return None, 0

def head_slug(s):
    out, dash = [], False
    for ch in str(s or '').strip().lower():
        if ('a' <= ch <= 'z') or ('0' <= ch <= '9'):
            out.append(ch)
            dash = False
        elif not dash and out:
            out.append('-')
            dash = True
    return ''.join(out).rstrip('-')

def head_alias(h):
    alias = head_slug(h.get('alias'))
    if alias:
        return alias
    backend, model = head_slug(h.get('backend')), head_slug(h.get('model'))
    if not backend:
        return model
    if model == backend or model.startswith(backend + '-'):
        return model
    if not model:
        return backend
    return backend + '-' + model

def head_names(name, spec):
    if not isinstance(spec, dict) or not isinstance(spec.get('review_heads'), list):
        return []
    out = []
    for h in spec['review_heads']:
        if not isinstance(h, dict) or not str(h.get('backend') or '').strip() or not str(h.get('model') or '').strip():
            continue
        alias = head_alias(h)
        try:
            n = int(h.get('replicas') or 0) or 1
        except (TypeError, ValueError):
            continue
        if not alias or n < 1 or n > MAX_REPLICAS:
            continue
        out += ['%s-%s-%d' % (name, alias, i) for i in range(1, n + 1)]
    return out

# Mirrors planACMMBoot: any of HIVE_LEVEL, the config's acmm_level or the
# persisted level makes the runtime apply a pack at boot.
def acmm_level_set(cfg):
    if os.environ.get('HIVE_LEVEL', '') or cfg.get('acmm_level'):
        return True
    try:
        with open(os.environ.get('HIVE_STATE_FILE', '/data/hive-state.json')) as sf:
            state = json.load(sf)
        return isinstance(state, dict) and bool(state.get('acmm_level'))
    except Exception:
        return False

names = set()
with open(os.environ['HIVE_COLLECT_CONFIG']) as f:
    cfg = yaml.safe_load(f) or {}

# Mirrors config.MaxAgentReplicasCap: max_agent_replicas raises the
# provisioning cap; unset, malformed or non-positive keeps the default, and
# config validation rejects what it must. Without this, a raised cap left
# replicas 6..N without a pre-created user, group and token cache file, so
# every gh call from them failed with token_cache_unavailable (#13166
# shape).
try:
    configured_cap = int(cfg.get('max_agent_replicas') or 0)
except (TypeError, ValueError):
    configured_cap = 0
if configured_cap > 0:
    MAX_REPLICAS = configured_cap

agents = cfg.get('agents', {})
agent_specs = {}
if isinstance(agents, dict):
    agent_specs = dict(agents)
elif isinstance(agents, list):
    agent_specs = {a['name']: a for a in agents if isinstance(a, dict) and 'name' in a}
lane, lane_max = autoscale_lane(cfg, agent_specs)
autoscale_max = {}
if lane:
    autoscale_max[lane] = lane_max
scanner_lane, scanner_max = scanner_autoscale_lane(cfg, agent_specs)
if scanner_lane and scanner_lane not in autoscale_max:
    autoscale_max[scanner_lane] = scanner_max
for name, spec in agent_specs.items():
    names.add(name)
    names.update(replica_names(name, spec, autoscale_max.get(name, 0)))
    names.update(head_names(name, spec))

# Also check pack YAML when an ACMM level is in force
if acmm_level_set(cfg):
    pack_dirs = os.environ.get('HIVE_PACK_DIRS', '/opt/hive/packs /data/packs').split()
    for p in [f for d in pack_dirs for f in glob.glob(os.path.join(d, 'level-*.yaml'))]:
        try:
            with open(p) as pf:
                pack = yaml.safe_load(pf) or {}
            pack_agents = pack.get('agents', [])
            if isinstance(pack_agents, list):
                for a in pack_agents:
                    if isinstance(a, dict) and 'name' in a:
                        names.add(a['name'])
            elif isinstance(pack_agents, dict):
                names.update(pack_agents.keys())
        except Exception:
            pass
print('\n'.join(sorted(names)))
PY
}

# hive_meetings_enabled succeeds when any config copy this boot can load has
# meetings.enabled: true — $HIVE_CONFIG (already the merge of the seed, the
# durable runtime copy and the dashboard overlay by the time this runs), the
# raw copies themselves, and HIVE_MEETINGS_ENABLED (checked by the caller), so
# a hive that turned meetings on through any of them provisions the Quorum
# user on the restart that applies it (#27635).
hive_meetings_enabled() {
  for _cfg in "$HIVE_CONFIG" "$HIVE_CONFIG_RUNTIME" "$HIVE_CONFIG_RUNTIME_LEGACY" /data/hive.yaml.dashboard; do
    [ -n "$_cfg" ] && [ -f "$_cfg" ] || continue
    if HIVE_CFG="$_cfg" python3 -c "
import os, sys
import yaml
with open(os.environ['HIVE_CFG']) as f:
    cfg = yaml.safe_load(f) or {}
sys.exit(0 if str(((cfg.get('meetings') or {}).get('enabled')) or '').strip().lower() == 'true' else 1)
" 2>/dev/null; then
      return 0
    fi
  done
  return 1
}

# hive_harden_runtime_config makes $1 readable by the user that reads it, and
# by nobody else: chown to dev:node, then chmod 0600.
#
# BOTH halves are load-bearing, and #5360 is what happens with only one.
#
# The mode half (#5342/#5331): every `cp` below that writes a PVC config copy
# creates the destination anew, and cp gives a newly created destination the
# SOURCE's mode — the ConfigMap seed and the bind-mounted hive.yaml are both
# 0644 — so the copy is re-widened to 0644 on every boot. Without the chmod
# the 0600 fix only holds from the first Config.Save() onward, and a hive that
# boots and never saves stays world-readable indefinitely. These files carry
# dashboard.auth_token (and github.token in PAT mode) and /data is
# world-traversable, so that is the dashboard owner credential readable by
# every unprivileged agent uid.
#
# The ownership half (#5360): those same `cp` calls run in the ROOT phase, so
# the destination is created root:root. chmod 600 on a root:root file grants
# access to root ALONE — and the hive process drops to dev (uid 1001) before
# it ever opens the config, so it reads back `permission denied` and startup
# aborts. The `chown -R dev:node /data` in the root-only block does NOT cover
# this: it is guarded by `[ "$DATA_OWNER" != "1001" ]` and src/Dockerfile
# already ships /data owned by dev:node, so on a fresh anonymous volume the
# guard is false and the recursive chown never runs at all. It is also far
# BELOW these call sites, so even when it does run it cannot help a file the
# config branch has not created yet.
#
# Do the chown FIRST and the chmod second. The reverse order leaves a window
# in which the file is 0644 and root-owned; chown does not clear the mode, so
# chown-then-chmod is never wider than 0600 for longer than the chown itself.
#
# Best-effort throughout: a read-only or foreign-owned PVC, or a container
# without CAP_CHOWN, must not abort boot. When the chown cannot be performed
# the chmod is deliberately skipped rather than applied to a file we do not
# own — locking a root-owned file to 0600 is precisely the #5360 failure, and
# a readable-but-wider file that boots beats a hardened one that cannot.
hive_harden_runtime_config() {
  [ -f "$1" ] || return 0
  # Already owned by the runtime user (the steady state after Config.Save(),
  # and every non-root boot) — just tighten the mode.
  if [ "$(stat -c '%u' "$1" 2>/dev/null || echo)" = "1001" ]; then
    chmod 600 "$1" 2>/dev/null || true
    return 0
  fi
  if chown "$HIVE_RUNTIME_USER:$HIVE_RUNTIME_GROUP" "$1" 2>/dev/null; then
    chmod 600 "$1" 2>/dev/null || true
  else
    echo "[entrypoint] WARN: cannot chown $1 to $HIVE_RUNTIME_USER:$HIVE_RUNTIME_GROUP — leaving its mode alone so the runtime user can still read it (0600 on a foreign-owned file is #5360). Is CAP_CHOWN in the pod's capabilities.add?"
  fi
}

# ── /data ownership as an INVARIANT, not a boot-time snapshot (#5369) ──
#
# HIVE_DATA_ROOT_PHASE_PATHS is the closed list of paths the root phase of this
# script creates under /data. It exists because the recursive
# `chown -R dev:node /data` further down is guarded on `[ "$DATA_OWNER" != 1001 ]`
# and src/Dockerfile already ships /data owned by dev:node — so on a normal boot
# the guard is FALSE and that chown never runs. Everything the root phase then
# creates keeps root:root, and the hive process (uid 1001, after the setpriv/gosu
# drop) cannot read it. #5360 was one instance of that; this list closes the class.
#
# The guard is NOT the bug and must stay. A recursive chown over an NFS-backed
# PVC with thousands of files costs minutes of startup. This list is the targeted
# alternative: a fixed set of shallow paths, chowned by NAME, so the cost is
# O(number of entries here) rather than O(size of the PVC) — and the invariant is
# restored without reintroducing the walk.
#
# MAINTENANCE RULE: if you add a root-phase write under /data, add its path here.
# hive_assert_runtime_readable below fails the boot LOUDLY, naming the path, when
# something in this list is unreadable to the runtime uid — so a forgotten entry
# surfaces as a named error at startup instead of as a silent EACCES later.
#
# Deliberately NOT in this list:
#   /data/agents/*, /data/beads/*  — chowned to per-agent hive-<name> UIDs by the
#     per-agent loop, not to dev. Sweeping them to dev would undo that isolation.
#   /data/secrets/bob_api_key      — mode 440, chowned at its own site, and read
#     by agent UIDs rather than by dev.
#   /data/.hive/proxy-ca-key.pem   — owner-only by design, chowned at its site.
HIVE_DATA_ROOT_PHASE_PATHS="
/data/.hive
/data/.hive/uid-isolation
/data/secrets
/data/config
/data/config/github-copilot
/data/home
/data/home/.config
/data/home/.bashrc
/data/home/.profile
"

# hive_sweep_root_phase_paths hands every existing entry of that list to the
# runtime user. Ownership ONLY — it never touches modes, because the modes are
# already deliberate at each site (2775 on /data/home, 710 on /data/secrets,
# 700 on /data/.hive) and re-deriving them here would be a second source of
# truth that silently drifts from the first.
#
# Non-recursive on purpose: `chown` without -R on a directory is a single
# syscall regardless of how many files are under it, which is what keeps the
# NFS cost bounded. Directory ENTRIES created by the root phase are named
# individually above; entries created later by dev or by an agent are already
# owned by their creator and are not ours to reassign.
#
# Fails OPEN, per #5368: a chown that cannot happen (no CAP_CHOWN, read-only or
# foreign-owned PVC) WARNs and continues. Nothing here is a security control —
# the modes set at each site are — so a failed chown must never abort a boot.
hive_sweep_root_phase_paths() {
  _sweep_failed=""
  for _p in $HIVE_DATA_ROOT_PHASE_PATHS; do
    [ -e "$_p" ] || continue
    # Never through a link: chown without -h acts on what the link names, and
    # /data/home is writable by every agent uid.
    [ -L "$_p" ] && continue
    # Already owned by the runtime user — the steady state on almost every
    # boot. Skip the syscall entirely so the common path costs one stat.
    [ "$(stat -c '%u' "$_p" 2>/dev/null || echo)" = "1001" ] && continue
    chown "$HIVE_RUNTIME_USER:$HIVE_RUNTIME_GROUP" "$_p" 2>/dev/null \
      || _sweep_failed="$_sweep_failed $_p"
  done
  if [ -n "$_sweep_failed" ]; then
    echo "[entrypoint] WARN: could not chown to $HIVE_RUNTIME_USER:$HIVE_RUNTIME_GROUP:$_sweep_failed — is CAP_CHOWN in the pod's capabilities.add? Continuing; the runtime user may hit EACCES on these paths."
  fi
  unset _p _sweep_failed
}

# hive_assert_runtime_readable is the #5369 assertion: immediately BEFORE the
# privilege drop, prove that the paths the hive process must read are actually
# readable by the uid it is about to become — and if not, say WHICH path.
#
# This is option 3 from the issue, and it is worth having no matter how good the
# sweep above is. #5360 took four merges to diagnose because the symptom was a
# bare `permission denied` from the Go binary with no indication of which file or
# why. The same fault caught here prints the path, its owner and its mode, before
# the process that would fail on it has even started.
#
# Cheap by construction: it stats a short fixed list and, where a real read is
# possible, does ONE open() per path as the runtime user. No directory walk.
#
# Non-fatal by design. A hive that boots degraded and tells you which file is
# wrong beats one that refuses to boot on a check that may itself be wrong — and
# on hosts without a `dev` account or without root there is no way to perform the
# authoritative test at all. The Go binary still enforces what it genuinely needs;
# this exists to NAME the fault first. The one true hard failure (an unreadable
# config) already exits from the config block above.
hive_assert_runtime_readable() {
  _assert_bad=""
  for _p in "$@"; do
    [ -e "$_p" ] || continue
    _owner="$(stat -c '%u' "$_p" 2>/dev/null || echo '')"
    # Owned by the runtime uid — readable by definition, no probe needed.
    [ "$_owner" = "1001" ] && continue
    # No usable stat (BSD stat has no -c; a stat-less image is conceivable).
    # We cannot evaluate this path, and a check that cannot evaluate must stay
    # SILENT rather than report a fault it did not observe. A warning that
    # fires on every path on every boot trains the operator to ignore the one
    # that is real — which is how #5360's actual signal got lost.
    [ -n "$_owner" ] || continue
    # Not owned by it. Try the real syscall as that user when we can, since
    # a foreign-owned file may still be perfectly readable via group or other
    # bits and flagging it on ownership alone would be a false alarm.
    if [ "$(id -u)" = "0" ] && command -v gosu >/dev/null 2>&1 \
       && id -u "$HIVE_RUNTIME_USER" >/dev/null 2>&1; then
      if [ -d "$_p" ]; then
        gosu "$HIVE_RUNTIME_USER" test -r "$_p" -a -x "$_p" 2>/dev/null && continue
      else
        gosu "$HIVE_RUNTIME_USER" test -r "$_p" 2>/dev/null && continue
      fi
    else
      # Cannot perform the authoritative test. Fall back to the mode bits: if
      # the "other" class can read it, the runtime user can too. This is weaker
      # than the open() above and is only used where the open() is impossible.
      case "$(stat -c '%a' "$_p" 2>/dev/null || echo 000)" in
        *[4567]) continue ;;
      esac
    fi
    _assert_bad="$_assert_bad
  $_p (owner uid=$_owner, mode=$(stat -c '%a' "$_p" 2>/dev/null || echo '?'))"
  done
  if [ -n "$_assert_bad" ]; then
    echo "[entrypoint] WARN (#5369): these paths are NOT readable by the runtime user '$HIVE_RUNTIME_USER' (uid 1001) that this process is about to become:$_assert_bad"
    echo "[entrypoint] WARN (#5369): they were created by the root phase and never handed over. Anything that reads them after the privilege drop will fail with EACCES. If a path above is a root-phase write, add it to HIVE_DATA_ROOT_PHASE_PATHS in this script."
  fi
  unset _p _owner _assert_bad
}

# Tighten pre-existing PVC config copies at boot. Files written before the
# 0600 fix (#5331) are world-readable. Routed through the helper above so
# these get the same chown-then-chmod treatment as the ones the `cp` calls
# recreate — a pre-existing root-owned copy is just as unreadable to dev.
for _cfg in "$HIVE_CONFIG_RUNTIME" "$HIVE_CONFIG_RUNTIME_LEGACY" /data/hive.yaml.dashboard; do
  hive_harden_runtime_config "$_cfg"
done
unset _cfg

# hive_file_mtime echoes a file's mtime as epoch seconds (0 when unreadable).
# Both stat dialects are tried because the image is Debian but the helper
# must also behave on the BusyBox/macOS shells the tests run under.
hive_file_mtime() {
  stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || echo 0
}

# hive_runtime_config_read echoes the path to read the persisted runtime
# config from: the new name when it is present and non-empty, else the
# legacy name when that is, else empty. Read-only — it never creates,
# renames or removes anything on the PVC.
#
# #17862: falling back to the legacy name is never routine any more. Every
# clean boot refreshes it from the runtime config (hive_refresh_legacy_fallback),
# so reaching it means the runtime config was lost or truncated since the
# last boot. Say so LOUDLY on stderr with both files' ages: a hive that
# silently booted a 3-month-old hive.yaml.bak (level 3 instead of 6) is the
# incident this guards against. When the legacy copy is OLDER than the
# runtime file it is replacing — i.e. the runtime file was written after
# the last refresh and then damaged — the WARN says the fallback is stale
# and names the overlay/audit paths an operator can reconstruct from.
hive_runtime_config_read() {
  if [ -f "$HIVE_CONFIG_RUNTIME" ] && [ -s "$HIVE_CONFIG_RUNTIME" ]; then
    echo "$HIVE_CONFIG_RUNTIME"
  elif [ -f "$HIVE_CONFIG_RUNTIME_LEGACY" ] && [ -s "$HIVE_CONFIG_RUNTIME_LEGACY" ]; then
    _rt_state="missing"
    _rt_mtime=0
    if [ -f "$HIVE_CONFIG_RUNTIME" ]; then
      _rt_state="present but EMPTY (0 bytes — likely truncated by a kill mid-save)"
      _rt_mtime="$(hive_file_mtime "$HIVE_CONFIG_RUNTIME")"
    fi
    _lg_mtime="$(hive_file_mtime "$HIVE_CONFIG_RUNTIME_LEGACY")"
    _now="$(date +%s)"
    _lg_age_h=$(( (_now - _lg_mtime) / 3600 ))
    echo "[entrypoint] WARN: runtime config $HIVE_CONFIG_RUNTIME is $_rt_state; FALLING BACK to legacy $HIVE_CONFIG_RUNTIME_LEGACY (last refreshed ${_lg_age_h}h ago)." >&2
    if [ "$_rt_mtime" -gt "$_lg_mtime" ] 2>/dev/null; then
      echo "[entrypoint] WARN: the legacy fallback is OLDER than the damaged runtime config ($(( (_rt_mtime - _lg_mtime) / 3600 ))h behind). Settings saved since then (acmm_level, agent roster, pauses, models) are NOT in this file — check /data/hive.yaml.dashboard and /data/audit.jsonl before trusting the booted config. See hivecommons/hive#17862." >&2
    fi
    unset _rt_state _rt_mtime _lg_mtime _now _lg_age_h
    echo "$HIVE_CONFIG_RUNTIME_LEGACY"
  fi
}

# hive_refresh_legacy_fallback copies a GOOD runtime config over the legacy
# fallback name so the fallback is at most one boot stale (#17862). Before
# this, hive.yaml.bak was frozen at the rename (Aug 2026) on every hive, and
# a truncated runtime file booted a months-old config.
#
# Only runs when THIS boot is reading from the new name (so the legacy file
# is strictly older, never the only copy — the Docker/LXC worry behind the
# original never-write rule) and the runtime file parses as YAML with a
# project section (so a half-written file is never promoted to fallback).
# Copies to a temp name and renames so the fallback is never itself
# truncated by a kill. Best-effort: a failure here only means the fallback
# stays at its previous age.
hive_refresh_legacy_fallback() {
  [ "$1" = "$HIVE_CONFIG_RUNTIME" ] || return 0
  [ -s "$HIVE_CONFIG_RUNTIME" ] || return 0
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import sys, yaml
with open(sys.argv[1]) as f:
    d = yaml.safe_load(f)
sys.exit(0 if isinstance(d, dict) and isinstance(d.get("project"), dict) else 1)
' "$HIVE_CONFIG_RUNTIME" 2>/dev/null || {
      echo "[entrypoint] WARN: $HIVE_CONFIG_RUNTIME does not parse as a hive config; legacy fallback $HIVE_CONFIG_RUNTIME_LEGACY left untouched" >&2
      return 0
    }
  fi
  if cmp -s "$HIVE_CONFIG_RUNTIME" "$HIVE_CONFIG_RUNTIME_LEGACY" 2>/dev/null; then
    return 0
  fi
  _lg_tmp="${HIVE_CONFIG_RUNTIME_LEGACY}.tmp.$$"
  if cp "$HIVE_CONFIG_RUNTIME" "$_lg_tmp" 2>/dev/null && mv -f "$_lg_tmp" "$HIVE_CONFIG_RUNTIME_LEGACY" 2>/dev/null; then
    hive_harden_runtime_config "$HIVE_CONFIG_RUNTIME_LEGACY"
    echo "[entrypoint] Legacy fallback $HIVE_CONFIG_RUNTIME_LEGACY refreshed from $HIVE_CONFIG_RUNTIME"
  else
    rm -f "$_lg_tmp" 2>/dev/null
    echo "[entrypoint] WARN: could not refresh legacy fallback $HIVE_CONFIG_RUNTIME_LEGACY from $HIVE_CONFIG_RUNTIME" >&2
  fi
  unset _lg_tmp
}

# hive_ghe_git_host echoes this hive's configured GitHub host when it is NOT
# public github.com (i.e. a GitHub Enterprise instance such as github.ibm.com),
# and nothing at all otherwise. Derived the same way the Go binary's
# GitHubConfig.HostLabel() derives it (pkg/config/config.go): prefer
# github.base_url, fall back to the host portion of github.api_url, strip the
# scheme and a trailing /api/v3.
#
# Defined here, at the top, because BOTH boot phases need it: the root phase
# writes /etc/gitconfig (which every agent UID reads) and the dev phase writes
# ~dev/.gitconfig. Deriving it once keeps the two from drifting apart, which is
# exactly the failure mode #5343 was.
hive_ghe_git_host() {
  _hgh_cfg="${HIVE_CONFIG:-/etc/hive/hive.yaml}"
  [ -f "$_hgh_cfg" ] || return 0
  python3 -c "
import sys, yaml
try:
    with open(sys.argv[1]) as f:
        cfg = yaml.safe_load(f) or {}
except Exception:
    sys.exit(0)
gh = cfg.get('github') or {}
pick = (gh.get('base_url') or gh.get('api_url') or '').strip()
if pick.startswith('https://'):
    pick = pick[len('https://'):]
elif pick.startswith('http://'):
    pick = pick[len('http://'):]
pick = pick.rstrip('/')
if pick.endswith('/api/v3'):
    pick = pick[: -len('/api/v3')]
host = pick.split('/', 1)[0]
if host and host.lower() != 'api.github.com' and host.lower() != 'github.com':
    print(host)
" "$_hgh_cfg" 2>/dev/null || true
}

# hive_git_bot_identity echoes the git identity every agent commits as, as a
# single "name<TAB>email" line, derived from the SAME config the Go binary uses
# for Config.EffectiveAIAuthor() (pkg/config/config.go):
#
#   1. project.ai_author, when set — the operator's explicit choice, always wins.
#   2. else, unless github.app_authored_prs is false, the App bot
#      "<github.app_slug or hivecommons-hive>[bot]" — but ONLY when the App is
#      usable (real app_id, not the placeholder sentinel, and an
#      installation_id), mirroring GitHubConfig.HasUsableApp(): a hive with no
#      installed App has no bot that can author anything.
#   3. else the legacy "kubestellar-hive <hive-bot@kubestellar.io>" pair, so a
#      hive that never opted in behaves exactly as before.
#
# The email depends on the SHAPE of the login (#6251, #6254):
#
#   - A plain login (project.ai_author naming a user) gets
#     "<login>@users.noreply.github.com", the address GitHub attributes to
#     that account. It is a syntactically valid address, so DCO accepts it.
#   - An App bot login ("<slug>[bot]") gets "<slug>@HIVE_GIT_BOT_EMAIL_DOMAIN"
#     (default hive.kubestellar.io) — the bracket-free form. GitHub's own
#     address for a bot is "<slug>[bot]@users.noreply.github.com", and that is
#     exactly what MUST NOT be written here: probot-dco validates the sign-off
#     email's syntax before it compares it to the author, and "[" "]" in the
#     local-part fail that check, so every commit authored with the bracketed
#     address is DCO-red forever — a matching Signed-off-by cannot fix it, a
#     second human sign-off cannot fix it, and there is no .github/dco.yml to
#     exempt it (measured on hivecommons/hive#6164: "hive-quality[bot]@users.
#     noreply.github.com is not a valid email address"). The App still owns the
#     PR (hive-open-pr) and the push (the credential helper); only the commit
#     author/sign-off address has to be a real one. This is the same shape the
#     agents' PRs that pass DCO already carry (quality@hive.kubestellar.io,
#     sec-check@hive.kubestellar.io), and it is the SAME address git commit -s
#     writes into the Signed-off-by trailer, so author and sign-off match.
#
# HIVE_GIT_BOT_EMAIL_DOMAIN is accepted only as [A-Za-z0-9.-] (it is written
# to a gitconfig line unquoted); anything else falls back to the default.
#
# WHY THIS EXISTS. /etc/gitconfig used to hardcode the public kubestellar-hive
# identity for every agent on every hive. A self-hosted hive with its own App
# then authored commits as a bot that does not exist for it, unattributed, and
# each agent improvised its own fix: one kick set the App login by hand, the
# next committed as "hive-quality <quality@hive.local>", the next as the
# hardcoded default — three identities on three consecutive PRs from the same
# agent. PR authorship (hive-open-pr) was already the App; commit authorship
# never was.
#
# Only [A-Za-z0-9._-] plus the literal "[bot]" suffix are accepted in a login;
# anything else falls back to the legacy pair rather than reaching a gitconfig
# line unquoted. Defined here because both boot phases need it — see
# hive_ghe_git_host.
hive_git_bot_identity() {
  _hgbi_cfg="${HIVE_CONFIG:-/etc/hive/hive.yaml}"
  _hgbi_login=""
  if [ -f "$_hgbi_cfg" ]; then
    _hgbi_login="$(python3 -c "
import re, sys, yaml
try:
    with open(sys.argv[1]) as f:
        cfg = yaml.safe_load(f) or {}
except Exception:
    sys.exit(0)
proj = cfg.get('project') or {}
gh = cfg.get('github') or {}
login = (proj.get('ai_author') or '').strip()
if not login and gh.get('app_authored_prs') is not False:
    try:
        app_id = int(gh.get('app_id') or 0)
        inst_id = int(gh.get('installation_id') or 0)
    except (TypeError, ValueError):
        app_id, inst_id = 0, 0
    # 999999999 is config.PlaceholderAppID — a claimed-but-unprovisioned hive.
    if app_id and app_id != 999999999 and inst_id:
        slug = (gh.get('app_slug') or '').strip() or 'hivecommons-hive'
        if slug.lower() == 'kubestellar-hive':
            slug = 'hivecommons-hive'
        if slug.lower() == 'kubestellar-hive-ghe':
            slug = 'hivecommons-hive-ghe'
        login = slug + '[bot]'
if re.fullmatch(r'[A-Za-z0-9._-]+(\\[bot\\])?', login):
    print(login)
" "$_hgbi_cfg" 2>/dev/null || true)"
  fi
  if [ -n "$_hgbi_login" ]; then
    case "$_hgbi_login" in
      *'[bot]')
        _hgbi_domain="${HIVE_GIT_BOT_EMAIL_DOMAIN:-hive.kubestellar.io}"
        if [ -z "$_hgbi_domain" ] \
           || [ "$(printf '%s' "$_hgbi_domain" | tr -cd 'A-Za-z0-9.-')" != "$_hgbi_domain" ]; then
          _hgbi_domain="hive.kubestellar.io"
        fi
        printf '%s\t%s@%s\n' "$_hgbi_login" "${_hgbi_login%\[bot\]}" "$_hgbi_domain"
        ;;
      *)
        printf '%s\t%s@users.noreply.github.com\n' "$_hgbi_login" "$_hgbi_login"
        ;;
    esac
  else
    printf 'kubestellar-hive\thive-bot@kubestellar.io\n'
  fi
}

# hive_write_system_gitconfig writes /etc/gitconfig — the SYSTEM-level git
# config, read by EVERY UID regardless of $HOME.
#
# WHY THIS EXISTS (#5343). The credential helper used to be installed with
# `git config --global`, which is per-$HOME. The entrypoint runs as dev
# (ENV HOME=/home/dev), so it landed in /home/dev/.gitconfig — while agents run
# under per-agent UIDs with HOME=/data/home/agents/<name>. Measured on a hosted
# GHE spoke: `su -s /bin/sh hive-quality -c 'git config --get-regexp credential'`
# returned NOTHING for both --global and --system, because there was no
# /etc/gitconfig either. Agents committed branches they could never push, and
# the failure surfaced only as a line inside an otherwise-healthy session.
#
# /etc/gitconfig is the right home for it: the helper is already a single
# system-wide binary at /usr/local/bin/git-credential-hive.sh, and a system file
# sidesteps the per-UID ownership question that a shared /data/home/.gitconfig
# would introduce (multiple agent UIDs, one directory).
#
# NO SECRET LIVES HERE. This file names a helper PATH and a bot identity. The
# token is minted by the helper, per agent, from the per-agent scoped cache. So
# 0644 (world-readable) is correct and required — every agent UID must read it.
#
# PRECEDENCE is safe: git reads system < global < local. /home/dev/.gitconfig
# still exists for the dev user and for the contributor-relay/local-mode paths,
# and it sets the SAME helper for the SAME hosts, so it shadows nothing. Agents
# have no global config at all, so for them the system file is the only layer.
#
# HIVE_SYSTEM_GITCONFIG is a TEST SEAM (same convention as sharedAgentHome in
# pkg/agent). It is never set in production; the regression test points it at a
# temp file so it can exercise the real writer without touching /etc.
hive_write_system_gitconfig() {
  _hwsg_path="${HIVE_SYSTEM_GITCONFIG:-/etc/gitconfig}"
  _hwsg_host="$(hive_ghe_git_host)"
  _hwsg_identity="$(hive_git_bot_identity)"
  _hwsg_name="${_hwsg_identity%%	*}"
  _hwsg_email="${_hwsg_identity#*	}"

  # Refuse a planted symlink: /etc/gitconfig is read by every UID including
  # root, so it must never be redirected somewhere agent-writable.
  if [ -L "$_hwsg_path" ]; then
    rm -f -- "$_hwsg_path" 2>/dev/null || true
  fi

  {
    echo "# Managed by the hive entrypoint (hivecommons/hive#5343). Regenerated on every boot."
    echo "# System-level so EVERY agent UID reads it regardless of \$HOME. Contains no secret:"
    echo "# it names a helper path; the helper mints the per-agent scoped token."
    echo "[user]"
    echo "	name = ${_hwsg_name}"
    echo "	email = ${_hwsg_email}"
    echo "[credential]"
    echo "	helper = "
    echo '[credential "https://github.com"]'
    echo "	helper = /usr/local/bin/git-credential-hive.sh"
    if [ -n "$_hwsg_host" ]; then
      echo "[credential \"https://${_hwsg_host}\"]"
      echo "	helper = /usr/local/bin/git-credential-hive.sh"
    fi
  } > "$_hwsg_path" 2>/dev/null || {
    echo "[entrypoint] WARN: could not write $_hwsg_path — agents may be unable to push (see hivecommons/hive#5343)"
    return 0
  }
  chmod 0644 "$_hwsg_path" 2>/dev/null || true
  if [ -n "$_hwsg_host" ]; then
    echo "[entrypoint] git credential helper wired system-wide in $_hwsg_path (github.com + GHE host ${_hwsg_host}) — readable by every agent UID"
  else
    echo "[entrypoint] git credential helper wired system-wide in $_hwsg_path (github.com) — readable by every agent UID"
  fi
  echo "[entrypoint] agents commit as ${_hwsg_name} <${_hwsg_email}> (system gitconfig)"
}

# Detect Kubernetes vs Docker environment
IS_KUBERNETES=false
if [ -n "${KUBERNETES_SERVICE_HOST:-}" ] || [ -f /var/run/secrets/kubernetes.io/serviceaccount/token ]; then
  IS_KUBERNETES=true
fi

if [ "$IS_KUBERNETES" = "true" ]; then
  # ── Kubernetes mode: the PVC runtime config is the boot input ──────
  #
  # PHASE 2 OF THE LAYER COLLAPSE. The ConfigMap is now a SEED — consulted
  # on first boot, when the PVC has no runtime config yet — and not a
  # per-boot input that has to be merged over.
  #
  # Why this is the right way round: the ConfigMap is frozen at provision
  # time and cannot be written by anything at runtime (the hub has only
  # `get` on ConfigMaps, spoke RBAC omits them entirely, and the hub has no
  # kubectl path to the heartbeat-only cluster at all). The runtime config on the PVC is the
  # only layer any component can actually write. Treating the writable
  # layer as the input — instead of merging it over a frozen one on every
  # boot — is what removes the "which layer wins" question that cost about
  # an hour during the 2026-07-31 GHE incident, when three read-only layers
  # were patched before the writable one was found.
  #
  # Measured before the change: on 50 readable spokes all three layers held
  # identical values for every identity field. The merge was recomputing a
  # result equal to its own input on every boot.
  HIVE_CONFIG_BOOT="$(hive_runtime_config_read)"
  if [ -n "$HIVE_CONFIG_BOOT" ]; then
    hive_refresh_legacy_fallback "$HIVE_CONFIG_BOOT"
    # Steady state: boot from what this hive last had. The ConfigMap seed is
    # deliberately NOT merged — it is frozen at provision and every field it
    # could contribute is either already here or re-asserted by the hub on
    # the next heartbeat (~30s), including hub.is_public.
    #
    # #17468: on hosted spokes the copy-config init container links the
    # config path to the runtime config, so the two are one file. cp would
    # refuse ("are the same file") and land in the read-only branch below.
    # -ef is POSIX-undefined but implemented by dash, busybox ash and bash,
    # and no POSIX test can ask "same inode" (#28543).
    # shellcheck disable=SC3013
    if [ "$HIVE_CONFIG_PATH" -ef "$HIVE_CONFIG_BOOT" ]; then
      echo "[entrypoint] K8s mode — booting from runtime config $HIVE_CONFIG_BOOT ($HIVE_CONFIG_PATH links to it; ConfigMap is a seed, not merged)"
    elif cp "$HIVE_CONFIG_BOOT" "$HIVE_CONFIG_PATH" 2>/dev/null; then
      echo "[entrypoint] K8s mode — booting from runtime config $HIVE_CONFIG_BOOT (ConfigMap is a seed, not merged)"
    else
      export HIVE_CONFIG="$HIVE_CONFIG_BOOT"
      echo "[entrypoint] K8s mode — config path read-only, using $HIVE_CONFIG_BOOT directly"
    fi
  elif [ -f "$HIVE_CONFIG_PATH" ] && [ -s "$HIVE_CONFIG_PATH" ]; then
    # FIRST BOOT ONLY. The copy-config init container now seeds the config path
    # solely when the PVC has no runtime config, so reaching here means this
    # hive has never written one.
    #
    # The overlay merge below is kept for one case that is real: a hive
    # REPROVISIONED onto an existing PVC has a dashboard overlay but no runtime
    # config, and dropping its overlay would silently discard the owner's agent
    # roster and level. On a genuinely new hive there is no overlay and the
    # merge is a no-op.
    # The copy-config init container re-seeded $HIVE_CONFIG_PATH from the
    # ConfigMap on this boot. Config saved via the dashboard (Config.Save
    # writes /etc/hive/hive.yaml, an emptyDir) would be silently lost —
    # so the Go binary also persists a secret-free overlay to the PVC
    # (/data/hive.yaml.dashboard) on every save, and we merge it over the
    # seed here, BEFORE the backup copy and before the agent-UID
    # enumeration below reads hive.yaml.
    #
    # Precedence: the overlay (last dashboard save) wins for everything
    # EXCEPT hub.is_public (hub-managed visibility), which the ConfigMap owns.
    # acmm_level follows the overlay (issue #1856) and falls back to the seed
    # only when the overlay has none.
    # A missing, empty, unparsable, or implausible overlay (no
    # project.org / agents) leaves the ConfigMap seed untouched.
    #
    # github.{app_id,installation_id,key_file}: a dashboard-installed (or
    # hub-pushed, post App-install-webhook) GitHub App is PVC-overlay-only
    # state — the ConfigMap seed is never updated after install and keeps
    # whatever placeholder it was provisioned with. The overlay must win
    # here too, and a seed that already shows a real installed App must
    # never be silently downgraded by a missing/placeholder overlay.
    HIVE_DASHBOARD_OVERLAY="/data/hive.yaml.dashboard"
    if [ -f "$HIVE_DASHBOARD_OVERLAY" ] && [ -s "$HIVE_DASHBOARD_OVERLAY" ]; then
      if python3 - "$HIVE_CONFIG_PATH" "$HIVE_DASHBOARD_OVERLAY" <<'PYEOF'
import os, sys, yaml

seed_path, overlay_path = sys.argv[1], sys.argv[2]
with open(seed_path) as f:
    seed = yaml.safe_load(f) or {}
with open(overlay_path) as f:
    overlay = yaml.safe_load(f) or {}

# Sanity: the overlay must look like a full hive config. Save()'s
# validateSaveGuard enforces this on write; re-check before trusting it.
if not isinstance(overlay, dict):
    sys.exit(1)
if not (overlay.get('project') or {}).get('org') or not overlay.get('agents'):
    sys.exit(1)

# GitHub App credentials installed at runtime via the dashboard (or pushed
# by the hub after the App install webhook fires — see
# pkg/dashboard/api.go handleConfigGitHub) are persisted ONLY to this
# overlay, never back to the ConfigMap. The ConfigMap seed for a freshly
# claimed/placeholder hive still carries the placeholder app_id/
# installation_id/key_file, so if the overlay is missing, truncated, or
# otherwise reverted to a placeholder-looking github block, letting the
# seed win here would silently wipe a live App installation on every
# restart (observed: a hive's installed App reverted to placeholder
# creds after a pod restart, 401-looping on every GitHub call). Treat a
# seed that already has a real (non-placeholder) app_id/installation_id
# as a signal this hive has an installed App — refuse to let a
# github-less or placeholder-looking overlay silently downgrade it.
seed_gh = seed.get('github') or {}
overlay_gh = overlay.get('github') or {}


def _looks_placeholder(gh):
    key_file = gh.get('key_file') or ''
    app_id = gh.get('app_id')
    installation_id = gh.get('installation_id')
    if not app_id or not installation_id:
        return True
    if isinstance(key_file, str) and 'PLACEHOLDER' in key_file.upper():
        return True
    return False


seed_has_real_app = isinstance(seed_gh, dict) and not _looks_placeholder(seed_gh)
overlay_has_real_app = isinstance(overlay_gh, dict) and not _looks_placeholder(overlay_gh)
if seed_has_real_app and not overlay_has_real_app:
    sys.stderr.write(
        "[entrypoint] github: overlay missing/placeholder app credentials but "
        "ConfigMap seed has a real app_id/installation_id — keeping the seed's "
        "github block to avoid wiping an installed GitHub App\n"
    )
    overlay['github'] = seed_gh
elif overlay_has_real_app:
    # The overlay's installed-App credentials win over the seed, per the
    # standard overlay-wins precedence — but only trust key_file if the
    # PEM it names actually exists on this PVC. A dangling reference
    # (e.g. an interrupted key write) must not silently authenticate with
    # a missing/placeholder file; fail loud instead of 401-looping quietly.
    #
    # BOTH delivery locations, not just the PVC (#4368). /secrets is the
    # provisioning mount, and the provisioning template used to seed
    # key_file=/secrets/gh-app-key.pem for every App-using hive while creating
    # that Secret entry only for hives provisioned WITH an inline private key.
    # Four hives shipped naming a file that would never exist — under the one
    # prefix this check did not look at, so the warning written for exactly
    # this symptom stayed silent on every one of them, and the fault first
    # surfaced as github_auth: fail hours later. A path outside both prefixes
    # is an operator's own location and is deliberately not second-guessed.
    key_file = overlay_gh.get('key_file') or ''
    if isinstance(key_file, str) and key_file.startswith(('/data/', '/secrets/')) and not os.path.isfile(key_file):
        where = 'the PVC' if key_file.startswith('/data/') else 'the provisioning secret mount'
        sys.stderr.write(
            "[entrypoint] WARNING: overlay github.key_file=%s does not exist on "
            "%s — GitHub App auth will fail until it is re-installed. An explicit "
            "key_file also short-circuits the fallback that would otherwise find a "
            "delivered key; leaving it unset lets the path be derived from app_id\n"
            % (key_file, where)
        )

# The dashboard OVERLAY wins for acmm_level: the ConfigMap seed only ever
# carries the provision-time level and is NOT updated when the level is
# changed via the dashboard/apply-pack (which persists to the overlay). So
# the seed value is stale after any level change, and letting it win here
# silently reverted the level on every restart (issue #1856: a hive raised
# to L5 dropped back to its provisioned L3 on the next pod restart). Only
# fall back to the seed's acmm_level when the overlay has none.
if seed.get('acmm_level') is not None and overlay.get('acmm_level') is not None and seed['acmm_level'] != overlay['acmm_level']:
    sys.stderr.write("[entrypoint] acmm_level: overlay=%s wins over stale ConfigMap seed=%s (issue #1856)\n" % (overlay['acmm_level'], seed['acmm_level']))
if 'acmm_level' not in overlay and 'acmm_level' in seed:
    overlay['acmm_level'] = seed['acmm_level']
# hub.is_public is genuinely hub-managed (updated live via heartbeat), so
# the seed still wins for it when set.
if isinstance(seed.get('hub'), dict) and 'is_public' in seed['hub']:
    overlay.setdefault('hub', {})['is_public'] = seed['hub']['is_public']

# Report drift (#25479): one WARN listing the dotted KEYS where the merged
# config differs from the ConfigMap seed, so an operator who keeps the seed in
# git learns it no longer describes the running hive. Keys only, never values,
# so a secret can not leak into the boot log. Lists are compared as leaves.
def _drift_keys(a, b, prefix=''):
    out = []
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b), key=str):
            out.extend(_drift_keys(a.get(k), b.get(k), prefix + str(k) + '.'))
    elif a != b:
        out.append(prefix[:-1])
    return out


_drift = _drift_keys(seed, overlay)
if _drift:
    sys.stderr.write(
        "[entrypoint] WARN: running config differs from the ConfigMap seed in %d key(s): %s "
        "(keys only; the seed in git no longer describes this hive) (#25479)\n"
        % (len(_drift), ', '.join(_drift))
    )

# Atomic replace so a failure mid-write can never corrupt the seed.
tmp_path = seed_path + '.merged'
with open(tmp_path, 'w') as f:
    yaml.safe_dump(overlay, f, default_flow_style=False, sort_keys=False)
os.replace(tmp_path, seed_path)
PYEOF
      then
        echo "[entrypoint] K8s mode — dashboard overlay merged over ConfigMap seed (overlay wins for acmm_level and github app creds; ConfigMap wins for hub.is_public)"
      else
        echo "[entrypoint] K8s mode — dashboard overlay invalid, using ConfigMap seed as-is"
      fi
    fi
    # Write the (merged) config as the disaster-recovery snapshot. Always
    # under the new name; the legacy file is left untouched on the PVC.
    #
    # Reaching this branch on a hive that USED to have a runtime config means
    # the safety gates it carried (review.require_labels, paused_repos, …)
    # are now whatever the seed says — usually nothing (#16438). The Go
    # binary compares the loaded config against hive.yaml.runtime.bak and
    # hive.yaml.dashboard at boot and WARNs per dropped gate (fatal with
    # config.refuse_gate_regression); an operator moving the runtime config
    # aside should name the copy hive.yaml.runtime.bak so it is found.
    cp "$HIVE_CONFIG_PATH" "$HIVE_CONFIG_RUNTIME" 2>/dev/null || true
    hive_harden_runtime_config "$HIVE_CONFIG_RUNTIME"
    echo "[entrypoint] K8s mode — ConfigMap is the seed, runtime config written to $HIVE_CONFIG_RUNTIME"
  else
    # Neither source exists: no runtime config on the PVC (checked first,
    # above) and no ConfigMap seed. There is nothing to boot from.
    echo "[entrypoint] ERROR: no runtime config at $HIVE_CONFIG_RUNTIME (or legacy $HIVE_CONFIG_RUNTIME_LEGACY) and no ConfigMap seed at $HIVE_CONFIG_PATH."
    echo "[entrypoint] Ensure the hive ConfigMap is created before deploying."
    exit 1
  fi
else
  # ── Docker mode: the PVC runtime config is the source of truth ─────
  # Unlike K8s there is no ConfigMap and no overlay here, so this file is a
  # boot INPUT, not a snapshot: it is restored over the config path (or read
  # directly when that path is read-only) on every boot, and it is the only
  # thing that makes a dashboard save survive a container recreation.
  #
  # During the migration a hive may still have only the legacy name. We read
  # whichever exists (new preferred) and always WRITE the new one, so the
  # first boot on new code seeds hive.yaml.runtime from the legacy content
  # without touching the legacy file itself.
  HIVE_CONFIG_SOURCE="$(hive_runtime_config_read)"
  hive_refresh_legacy_fallback "$HIVE_CONFIG_SOURCE"
  if [ -f "$HIVE_CONFIG_PATH" ] && [ -s "$HIVE_CONFIG_PATH" ] && [ -z "$HIVE_CONFIG_SOURCE" ]; then
    # First boot: config exists but no PVC runtime config yet — seed it
    cp "$HIVE_CONFIG_PATH" "$HIVE_CONFIG_RUNTIME"
    hive_harden_runtime_config "$HIVE_CONFIG_RUNTIME"
    echo "[entrypoint] First boot — config seeded to PVC: $HIVE_CONFIG_RUNTIME"
  elif [ -f "$HIVE_CONFIG_PATH" ] && [ -s "$HIVE_CONFIG_PATH" ] && [ -n "$HIVE_CONFIG_SOURCE" ]; then
    # The PVC runtime config is the source of truth (updated by Save()).
    # Try to copy it over the config path; if read-only (Docker bind mount),
    # override HIVE_CONFIG so the Go binary reads from the PVC directly.
    if cp "$HIVE_CONFIG_SOURCE" "$HIVE_CONFIG_PATH" 2>/dev/null; then
      echo "[entrypoint] PVC runtime config restored to config path (from $HIVE_CONFIG_SOURCE)"
    else
      export HIVE_CONFIG="$HIVE_CONFIG_SOURCE"
      echo "[entrypoint] Config path is read-only — using $HIVE_CONFIG_SOURCE directly"
    fi
    # Migration: if we booted from the legacy name, also seed the new name so
    # the next boot finds it. Copy, never rename — the legacy file stays put
    # as the untouched fallback until Save() takes over writing the new one.
    if [ "$HIVE_CONFIG_SOURCE" = "$HIVE_CONFIG_RUNTIME_LEGACY" ]; then
      if cp "$HIVE_CONFIG_RUNTIME_LEGACY" "$HIVE_CONFIG_RUNTIME" 2>/dev/null; then
        hive_harden_runtime_config "$HIVE_CONFIG_RUNTIME"
        echo "[entrypoint] Migration — seeded $HIVE_CONFIG_RUNTIME from legacy $HIVE_CONFIG_RUNTIME_LEGACY (legacy left in place)"
      fi
    fi
  elif [ -f "$HIVE_CONFIG_PATH" ] && [ ! -s "$HIVE_CONFIG_PATH" ] && [ -n "$HIVE_CONFIG_SOURCE" ]; then
    # Config was wiped to 0 bytes (Watchtower recreation) but the PVC copy exists — restore
    cp "$HIVE_CONFIG_SOURCE" "$HIVE_CONFIG_PATH"
    echo "[entrypoint] RECOVERED: $HIVE_CONFIG_PATH was empty (0 bytes), restored from $HIVE_CONFIG_SOURCE"
  elif [ -f "$HIVE_CONFIG_PATH" ] && [ ! -s "$HIVE_CONFIG_PATH" ]; then
    # Config is empty and no PVC copy exists — fatal, cannot recover
    echo "[entrypoint] ERROR: $HIVE_CONFIG_PATH exists but is empty (0 bytes)."
    echo "[entrypoint] No runtime config found at $HIVE_CONFIG_RUNTIME (or legacy $HIVE_CONFIG_RUNTIME_LEGACY)."
    echo "[entrypoint] This usually happens after 'docker compose down -v' wipes the data volume."
    echo "[entrypoint] Restore your hive.yaml from backup or version control and restart."
    exit 1
  fi
fi

# ── Cleanup stale stderr logs from previous agent launches ────────────
STDERR_LOG_MAX_AGE_MINUTES=60
find /tmp -maxdepth 1 -name '.hive-launch-stderr-*.log' -mmin +"$STDERR_LOG_MAX_AGE_MINUTES" -delete 2>/dev/null || true

# ── Root-only setup (runs once, then re-execs as dev) ──────────────────
if [ "$(id -u)" = "0" ]; then
  # ── CAP_NET_ADMIN bounding-set probe (#3760 follow-up) ──────────────────
  # Computed ONCE, here, up front — root's own bounding set does not change
  # for the rest of this block, so both consumers below (the forced-egress
  # FATAL branch and the ambient-cap-raise NOTICE branch further down) read
  # the same value instead of re-deriving it. CAP_NET_ADMIN is capability
  # number 12, so its bitmask is (1<<12) == 0x1000. (0x2000 would be bit 13 /
  # CAP_NET_RAW — which IS in the docker default bounding set, so testing
  # 0x2000 would wrongly read as "present" on a self-hosted spoke.) Read the
  # bounding set from /proc/self/status (a hex bitmask) and test the bit with
  # a pure-shell arithmetic AND (no external tools).
  _cap_net_admin_in_bset=false
  _capbnd_hex="$(grep -m1 '^CapBnd:' /proc/self/status 2>/dev/null | awk '{print $2}')"
  if [ -n "$_capbnd_hex" ]; then
    # 0x1000 == CAP_NET_ADMIN (bit 12). `$(( ))` parses the 0x-prefixed hex.
    if [ $(( 0x${_capbnd_hex} & 0x1000 )) -ne 0 ]; then
      _cap_net_admin_in_bset=true
    fi
  fi

  # Fix ownership of mounted volumes (may be root-owned from host bind mounts).
  # Skip recursive chown if /data is already owned by dev — critical for NFS
  # where recursive chown over thousands of files causes multi-minute delays.
  DATA_OWNER=$(stat -c '%u' /data 2>/dev/null || echo "0")
  if [ "$DATA_OWNER" != "1001" ]; then
    echo "[entrypoint] Fixing /data ownership (currently uid=$DATA_OWNER)..."
    chown -R dev:node /data 2>/dev/null || true
  fi
  chown dev:node /home/dev 2>/dev/null || true
  chown dev:node /etc/hive/hive.yaml 2>/dev/null || true

  # Keep the MITM CA private key out of /data's agent-writable namespace.
  # /data contains shared agent state and may be group-writable on PVCs. The
  # certificate remains at /data/proxy-ca.pem because agents need to trust it,
  # but the private key lives below an owner-only directory. If the legacy key
  # is present, discard the old CA pair so a key that may already have been
  # copied by an agent can never remain trusted. Reject symlinks so the proxy
  # cannot be redirected to an attacker-controlled path.
  mkdir -p /data/.hive && chown dev:node /data/.hive 2>/dev/null || true
  chmod 700 /data/.hive 2>/dev/null || true
  mkdir -p "$HIVE_UID_ISOLATION_MARKER_DIR"
  chown dev:node "$HIVE_UID_ISOLATION_MARKER_DIR" 2>/dev/null || true
  chmod 0700 "$HIVE_UID_ISOLATION_MARKER_DIR" 2>/dev/null || true
  if [ -L /data/.hive/proxy-ca-key.pem ]; then
    rm -f -- /data/.hive/proxy-ca-key.pem 2>/dev/null || true
  fi
  if [ -L /data/proxy-ca-key.pem ] || [ -f /data/proxy-ca-key.pem ]; then
    # A key that was exposed in the old location may already have been copied
    # by an agent. Do not migrate it: discard the old key and certificate so
    # the proxy creates a fresh CA pair on this boot.
    rm -f -- /data/proxy-ca-key.pem /data/proxy-ca.pem /data/proxy-ca-bundle.pem 2>/dev/null || true
  fi
  chmod 600 /data/.hive/proxy-ca-key.pem 2>/dev/null || true

  # Ensure the PVC secrets dir the dashboard writes API keys into
  # (/data/secrets/litellm_api_key) exists and is owned by the dev user.
  # The Go binary runs as non-root (uid 1001) and CANNOT chown, so if this
  # dir ever ends up root-owned the key save fails with EACCES. We create
  # and chown it here (as root, before dropping to dev) UNCONDITIONALLY —
  # not gated on DATA_OWNER — because the recursive /data chown above is
  # skipped when /data is already dev-owned, which would leave a
  # root-owned /data/secrets uncorrected.
  #
  # Mode 710, not 700: the directory needs group EXECUTE so agent UIDs (2001+,
  # group node) can TRAVERSE it to open /data/secrets/bob_api_key, which the
  # bobshell CLI reads as the agent (see the bob_api_key chmod 440 below).
  # Execute-without-read means agents can open that one path by name but
  # cannot LIST the directory, so other secrets in here are not enumerable.
  # Per-file modes remain the actual access control.
  mkdir -p /data/secrets && chown dev:node /data/secrets 2>/dev/null || true
  chmod 710 /data/secrets 2>/dev/null || true
  # The dashboard writes this file as dev with mode 600 (bobKeyFileMode); the
  # agent UID must be able to read it. Re-apply on every boot so a key saved
  # before this fix shipped is corrected without re-entering it.
  if [ -f /data/secrets/bob_api_key ]; then
    chown dev:node /data/secrets/bob_api_key 2>/dev/null || true
    chmod 440 /data/secrets/bob_api_key 2>/dev/null || true
  fi

  # The ttyd Unix socket's directory (GHSA-4gvf-ww8h-xwq9; see the ttyd
  # startup block at the bottom of this script): dev-owned and 0700, so only
  # the hive's own uid — ttyd, the Go dashboard and the Node proxy, all dev —
  # can traverse to the socket. Group is deliberately NOT node: group node IS
  # the agents, and the socket is a writable terminal into this container.
  # Created here because /var/run is root-owned and the dev phase cannot mkdir
  # under it; the dev phase verifies the mode and falls back to TCP when it is
  # wrong.
  _ttyd_sock_dir="$(dirname "${HIVE_TTYD_SOCKET:-/var/run/hive/ttyd.sock}")"
  mkdir -p "$_ttyd_sock_dir" && chown dev:node "$_ttyd_sock_dir" 2>/dev/null || true
  chmod 700 "$_ttyd_sock_dir" 2>/dev/null || true
  unset _ttyd_sock_dir
  mkdir -p /var/run/hive-metrics && chown dev:node /var/run/hive-metrics 2>/dev/null || true
  mkdir -p /var/run/hive-metrics/agent-tokens && chown dev:node /var/run/hive-metrics/agent-tokens 2>/dev/null || true
  # 0755 explicitly, not umask-dependent: gh-wrapper.sh's author gate trusts
  # the bot-identity file in this directory BECAUSE no agent UID can write here
  # (#4044). Group is "node" — which every agent is a member of — so a
  # group-writable mode would let any agent swap that file and spoof the
  # identity the gate validates against. Re-asserted on every boot.
  chmod 755 /var/run/hive-metrics/agent-tokens 2>/dev/null || true
  # The token-access audit log (GET /api/token-access) is NOT agent-writable
  # (#6287). v4 pre-created it dev:node 0664 so the per-UID wrappers could
  # append to it directly, which handed every agent (all in group node) the
  # power to truncate or forge the trail of its own token use. The wrappers
  # now drop one event file each into the spool below and the Go process
  # (running as dev) ingests them into the log, attributing each event to
  # the uid that owns the spool file. The log is therefore dev-owned 0600:
  # no group bit at all, because group node IS the agents. Re-asserted on
  # every boot so a 0664 file left by an older image is tightened, not
  # trusted. The Go side (PrepareTokenAccessAudit) creates the spool with
  # drop-box perms and re-tightens the log on every ingest pass; this is the
  # root-phase belt to that braces, so the mode holds even if the file is
  # somehow not dev-owned. NEVER give this file a group or other bit.
  touch /var/run/hive-metrics/token-access.jsonl 2>/dev/null || true
  chown dev:node /var/run/hive-metrics/token-access.jsonl 2>/dev/null || true
  chmod 600 /var/run/hive-metrics/token-access.jsonl 2>/dev/null || true
  # Drop-box for the wrappers' events: dev-owned, group node can create and
  # rename its own files but cannot list (0730), setgid so dropped files
  # inherit group node (readable by dev), sticky so only a file's owner or
  # dev can unlink it. Mirrors pkg/github's requestDirMode drop-box.
  mkdir -p /var/run/hive-metrics/token-access-events 2>/dev/null || true
  chown dev:node /var/run/hive-metrics/token-access-events 2>/dev/null || true
  chmod 3730 /var/run/hive-metrics/token-access-events 2>/dev/null || true

  # Fix permissions on bind-mounted secret files (host may own them as
  # a different UID with mode 600, making them unreadable by dev/UID 1001)
  chown dev:node /secrets/*.pem 2>/dev/null || true
  # Owner-only (0600): the GitHub App private key is consumed IN-PROCESS by the
  # Go binary, ttyd, and git — all running as dev (the owner) — so 0600 keeps
  # every legitimate reader while removing group/other read. Agents run as
  # separate UIDs (2001+) and MUST NOT be able to read the org-level App key
  # (a prompt-injected agent could otherwise exfiltrate it). Was 0644.
  chmod 600 /secrets/*.pem 2>/dev/null || true
  # API-key files are not .pem, so they need the same treatment. Without this
  # a host-side mode-600 file owned by a foreign UID reads as EACCES from the
  # Go binary (uid 1001), and every key-file read swallows the error — the key
  # silently resolves to "" and the backend looks unconfigured. Mode 400:
  # owner-read only (stricter than the .pem files, which ttyd/git also read).
  #
  # bob_api_key is the ONE exception and must be 440 (group node), not 400.
  # Every other key here is consumed IN-PROCESS by the Go binary running as
  # dev, so owner-read is sufficient. bob is different: the bobshell CLI reads
  # BOBSHELL_API_KEY itself while running AS THE AGENT UID (2001+, group node),
  # so a 400 dev-owned file is EACCES for it. The key then resolves empty and
  # bob silently falls back to the W3ID browser SSO flow that cannot complete
  # in a pod — the fleet-wide "stuck at the auth prompt" bug. Group-read only;
  # never world-readable.
  key_file=/secrets/litellm_api_key
  if [ -f "$key_file" ]; then
    chown dev:node "$key_file" 2>/dev/null || true
    chmod 400 "$key_file" 2>/dev/null || true
  fi
  if [ -f /secrets/bob_api_key ]; then
    chown dev:node /secrets/bob_api_key 2>/dev/null || true
    chmod 440 /secrets/bob_api_key 2>/dev/null || true
  fi

  # Copy read-only mounted secrets so dev user can read them
  if [ -f /etc/hive/gh-app-key.pem ]; then
    cp /etc/hive/gh-app-key.pem /var/run/hive-metrics/gh-app-key.pem
    chown dev:node /var/run/hive-metrics/gh-app-key.pem
    chmod 400 /var/run/hive-metrics/gh-app-key.pem
    export GH_APP_KEY_FILE=/var/run/hive-metrics/gh-app-key.pem
  fi

  # Seed data files from image into /data if they don't already exist
  if [ -d /opt/hive/seed-data ]; then
    echo "[entrypoint] Seeding data files..."
    cp -rn /opt/hive/seed-data/* /data/ 2>/dev/null || true
  fi

  # The seed copy above runs as root, so everything it creates is root-owned.
  # Roster agents get re-chowned to their own hive-<agent> UID in the
  # per-agent loop below, but /data/agents ITSELF and any seeded directory for
  # an agent no longer in the roster stay root-owned forever. (The retired
  # "reviewer" seed that used to be the example here is gone: it was a
  # byte-copy of ci-maintainer's CI/coverage stat strip and any spoke that
  # later created a "reviewer" agent inherited it, #7411.) The permissions watcher runs as dev after the
  # privilege drop, cannot chown, and would warn about them on every tick
  # (#4488). This is the one moment we are still root and the chown actually
  # succeeds, so hand root-owned agent-data entries to dev:node NOW.
  # Entries already owned by an agent UID or dev are left untouched.
  if [ -d /data/agents ]; then
    if [ "$(stat -c '%u' /data/agents 2>/dev/null || echo 0)" = "0" ]; then
      chown dev:node /data/agents 2>/dev/null || true
      chmod g+rwX /data/agents 2>/dev/null || true
    fi
    for _seeded_dir in /data/agents/*/; do
      [ -d "$_seeded_dir" ] || continue
      # The trailing-slash glob also matches a link to a directory; a
      # recursive chown/chmod must never start from one.
      [ -L "${_seeded_dir%/}" ] && continue
      if [ "$(stat -c '%u' "$_seeded_dir" 2>/dev/null || echo 0)" = "0" ]; then
        chown -R dev:node "$_seeded_dir" 2>/dev/null || true
        chmod -R g+rwX "$_seeded_dir" 2>/dev/null || true
      fi
    done
  fi

  # Create beads symlinks: /home/dev/<agent>-beads -> /data/beads/<agent>
  if [ -d /etc/hive/agents ] || [ -d /data/beads ]; then
    mkdir -p /home/dev /data/beads
    if [ -d /etc/hive/agents ]; then
      for envfile in /etc/hive/agents/*.env; do
        [ -f "$envfile" ] || continue
        agent="$(basename "$envfile" .env)"
        mkdir -p "/data/beads/${agent}"
        ln -sfn "/data/beads/${agent}" "/home/dev/${agent}-beads"
        echo "[entrypoint] Beads symlink: /home/dev/${agent}-beads -> /data/beads/${agent}"
      done
    fi
    for beaddir in /data/beads/*/; do
      [ -d "$beaddir" ] || continue
      agent="$(basename "$beaddir")"
      if [ ! -L "/home/dev/${agent}-beads" ]; then
        ln -sfn "/data/beads/${agent}" "/home/dev/${agent}-beads"
        echo "[entrypoint] Beads symlink: /home/dev/${agent}-beads -> /data/beads/${agent}"
      fi
    done
    chown dev:node /home/dev 2>/dev/null || true
    if [ "$DATA_OWNER" != "1001" ]; then
      chown -R dev:node /data/beads 2>/dev/null || true
      chmod -R g+rwX /data/beads 2>/dev/null || true
    fi
    # UNCONDITIONAL group repair (fma incident, llm-d-fast-model-actuation):
    # OpenShift's restricted SCC assigns the namespace a random fsGroup
    # (e.g. 1001670000); kubelet chgrps the PVC to it WITH setgid on mount, so
    # bead dirs created afterwards inherit that foreign gid at mode 0770. The
    # hive server drops to dev (groups node + hive-launch) at privilege drop,
    # losing the fsGroup supplementary group, and then EACCESes on every store
    # at startup — the advisory digest builds empty and silently goes stale
    # while agents keep writing findings. The DATA_OWNER-gated chown above
    # never fires (fsGroup changes group, not owner), so re-group the beads
    # tree to node on every boot while we are still root. The tree is small
    # (JSON ledgers), so the recursive walk is cheap even on NFS.
    chgrp -R node /data/beads 2>/dev/null || true
    chmod -R g+rwX /data/beads 2>/dev/null || true
  fi

  # Shared CLI auth/cache lives in /data/home (persistent volume).
  # Make it group-writable so all agent UIDs (node group) can use it.
  # The manager sets HOME=/data/home for agent tmux sessions.
  mkdir -p /data/home/.config /data/home/.copilot /data/home/.claude/session-env /data/home/.codex /data/home/.gemini/antigravity-cli /data/home/.gemini/antigravity-cli/cache /data/home/.bob/settings /data/config/github-copilot /home/dev/.config
  # $HOME itself must be group-writable, not just its children. bob calls
  # mkdirSync('$HOME/.bob') on first run, which needs write on /data/home — a
  # 0755 root-owned $HOME makes that EACCES even though every child dir below
  # is perfectly writable. 2775 = rwxrwxr-x + setgid (new entries inherit node).
  chmod 2775 /data/home 2>/dev/null || true
  chown dev:node /data/home 2>/dev/null || true
  # User Sessions (dashboard feature) run each session's tmux server + CLI as
  # its OWN uid from a reserved range (HIVE_SESSION_UID_BASE, default 20001+),
  # in neither group node (every agent) nor hive-launch (su-exec). Two filesystem
  # consequences, both re-asserted every boot:
  #
  #  1. Keep that uid OUT of the shared state. /data/home holds the fleet's
  #     vendor logins and every agent's home; it is group-only (2770) because
  #     agents and dev are all in group node and nothing else needs it. A
  #     session uid is "other", so it cannot even traverse /data/home. The
  #     /data/secrets (710 dev:node), /data/.hive (700) and /secrets/*.pem (600)
  #     modes already exclude "other"; /data itself only gets o+x (traverse, no
  #     listing) so the session can reach its own sandbox below.
  #  2. Create the sandbox root: traverse-only (0711), dev-owned. Each session's
  #     directory beneath it is created by the Go runtime through su-exec as
  #     root:hive-launch 0751 with session-owned children (usersession_home.go).
  chmod 2770 /data/home 2>/dev/null || true
  chmod o+x /data 2>/dev/null || true
  _sess_sandbox="${HIVE_SESSIONS_SANDBOX_DIR:-/data/session-sandbox}"
  mkdir -p "$_sess_sandbox" 2>/dev/null || true
  chown dev:node "$_sess_sandbox" 2>/dev/null || true
  chmod 0711 "$_sess_sandbox" 2>/dev/null || true
  unset _sess_sandbox
  # Per-agent interactive HOMEs live here (#4596): the manager provisions
  # /data/home/agents/<name> per agent at launch, bridged by symlinks back to
  # the shared dot-dirs below. 0755: every agent UID traverses it, none write
  # directly in it (each agent's own home is chowned to that agent).
  mkdir -p /data/home/agents
  chmod 0755 /data/home/agents 2>/dev/null || true
  chown dev:node /data/home/agents 2>/dev/null || true
  chmod 2770 /data/home/.copilot 2>/dev/null || true
  chown dev:node /data/home/.copilot 2>/dev/null || true
  chmod 2775 /data/home/.claude /data/home/.claude/session-env 2>/dev/null || true
  chown dev:node /data/home/.claude /data/home/.claude/session-env 2>/dev/null || true
  # hive_shared_dir_sticky DIR... — add the sticky bit to the shared CLI
  # directories whose files the root-run perm guard and the in-process Go
  # writers rename over: in a group-writable directory only the sticky bit
  # keeps a dev-owned entry from being removed or replaced by another uid.
  # Under the per-agent home layout every CLI rewrites its own copy inside
  # /data/home/agents/<name>, so nothing legitimate renames over a dev-owned
  # file here. The legacy whole-directory layout (HIVE_SHARED_AGENT_HOME=1)
  # does — each agent uid refreshes the shared file in place — so the bit is
  # left off there. Group bits are untouched; the existing 2770/2775 stays.
  # Only directories that are real directories get it: a chmod through a
  # symlink would land on whatever the link names.
  hive_shared_dir_sticky() {
    [ "${HIVE_SHARED_AGENT_HOME:-0}" = "1" ] && return 0
    for _d; do
      if [ -d "$_d" ] && ! [ -L "$_d" ]; then
        chmod +t "$_d" 2>/dev/null || true
      fi
    done
    return 0
  }
  hive_shared_dir_sticky /data/home /data/home/.claude /data/home/.copilot
  # Codex (newer method) writes a local sqlite state db under $HOME/.codex —
  # pre-create it group-writable + setgid so every agent UID (node group) can
  # init it, matching .claude/.copilot. Without this, switching an agent to the
  # codex backend fails with "Permission denied" initializing state_N.sqlite.
  #
  # Only the directory itself is re-owned here. The recursive pass over the
  # existing tree (tens of thousands of session/sqlite files on a mature spoke)
  # runs in hive_run_uid_isolation_migration, off PID 1's startup path: on a
  # shared NFS server a synchronous `chown -R` here held the fleet's daily
  # rollout at ~3 min per boot, past the stale 160s startup budget, and 40 LKE
  # spokes crash-looped in lock-step (2026-10-26).
  chmod 2775 /data/home/.codex 2>/dev/null || true
  chown dev:node /data/home/.codex 2>/dev/null || true
  # Antigravity (`agy`) persists its OAuth session to
  # $HOME/.gemini/antigravity-cli/antigravity-oauth-token. Pre-create the tree
  # group-writable + setgid for the same reason as .codex above.
  #
  # This was measured, not assumed. On a live hive .gemini existed at 2750 —
  # group READ-only, because nothing here had ever created or repaired it and
  # agy made it itself. The agent UID could not write the directory, so every
  # sign-in succeeded in-process and then evaporated: `agy models` in any new
  # process reported "Please sign in", and each hive restart lost the session
  # again. The operator saw four consecutive logins "fail" with no error that
  # named a permission. One chmod produced the token file immediately.
  #
  # 2770 rather than .codex's 2775: this directory holds an OAuth token, so it
  # follows .copilot/.bob in keeping world off it.
  #
  # antigravity-cli/ is pre-created rather than left to agy (hivecommons/hive
  # #5734). The token is one level DEEPER than the guard's watch, and a watch
  # can only be established on a directory that exists — so a subdirectory agy
  # creates itself after boot may never be covered, depending on the
  # inotify-tools version's handling of directories created under a recursive
  # watch. Creating it here removes that dependency entirely: the directory is
  # on disk, with the right mode, before any watch is set up.
  chmod 2770 /data/home/.gemini /data/home/.gemini/antigravity-cli /data/home/.gemini/antigravity-cli/cache 2>/dev/null || true
  # Non-recursive for the same reason as .codex above; the tree is re-owned in
  # the background worker.
  chown dev:node /data/home/.gemini /data/home/.gemini/antigravity-cli /data/home/.gemini/antigravity-cli/cache 2>/dev/null || true
  # bob writes installation_id, settings.json, trustedFolders.json and tmp/ under
  # $HOME/.bob, plus custom modes under $HOME/.bob/settings. Pre-create both
  # group-writable + setgid so the FIRST agent to launch (a 2001+ UID in group
  # node) never has to mkdir them itself — that mkdir is what failed with EACCES
  # in #2284/#2253. Pre-creating also removes the ordering dependency on which
  # process touches .bob first. 2770: no world access, these hold auth settings.
  chmod 2770 /data/home/.bob /data/home/.bob/settings 2>/dev/null || true
  chown dev:node /data/home/.bob /data/home/.bob/settings 2>/dev/null || true
  # Not antigravity-cli/ or its cache/: those are bridged into each agent home
  # as directories, so agy renames its token there under the agent's own uid.
  hive_shared_dir_sticky /data/home/.gemini /data/home/.bob
  ln -sfn /data/config/github-copilot /home/dev/.config/github-copilot
  ln -sfn /data/config/github-copilot /data/home/.config/github-copilot
  ln -sfn /data/home/.copilot /home/dev/.copilot
  # Set group-write + setgid on shared dirs — skip if already done (saves 100s+ on NFS).
  # The polling perm guard handles ongoing config.json fixes regardless.
  # The sampled set MUST include every dir the repair below is relied on to fix.
  # It previously sampled only .copilot and .claude, so a hive whose those two
  # were already correct skipped the whole-tree repair forever — leaving
  # /data/home itself at its original root-owned 0755 and making bob's
  # mkdir('$HOME/.bob') fail with EACCES (#2284). /data/home and .bob are sampled
  # too so that gap cannot reopen.
  NEED_PERM_FIX=false
  if [ -d "/data/home/.copilot" ] && [ -d "/data/home/.claude" ]; then
    for perm_dir in /data/home /data/home/.copilot /data/home/.claude /data/home/.gemini /data/home/.bob; do
      # Missing dir → repair. Default 755 → repair (no group-write/setgid).
      DIR_PERMS=$(stat -c '%a' "$perm_dir" 2>/dev/null || echo "755")
      case "$DIR_PERMS" in
        27[0-9][0-9]|37[0-9][0-9]) ;; # already has group-write + setgid
        *) NEED_PERM_FIX=true ;;
      esac
    done
  else
    NEED_PERM_FIX=true
  fi
  _home_marker="${HIVE_UID_ISOLATION_MARKER_DIR}/home.ready"
  HIVE_HOME_MODE_REPAIR_NEEDED="$NEED_PERM_FIX"
  HIVE_HOME_MIGRATION_NEEDED=false
  if [ "$NEED_PERM_FIX" = "true" ] \
     || ! hive_uid_isolation_marker_matches "$_home_marker" "$HIVE_UID_ISOLATION_REVISION"; then
    # Invalidate synchronously, before the Go process can read the UID map.
    # The expensive repair itself runs in hive_run_uid_isolation_migration.
    rm -f "$_home_marker" 2>/dev/null || true
    HIVE_HOME_MIGRATION_NEEDED=true
    echo "[entrypoint] /data/home permission migration scheduled in background"
  else
    echo "[entrypoint] /data/home ownership marker and perms OK — skipping"
  fi
  chown dev:node /home/dev/.config 2>/dev/null || true
  # Copilot CLI rewrites config.json with 0600 on every token refresh,
  # locking out other agent UIDs. Run inotify (if available) AND polling
  # as belt-and-suspenders — inotify is unreliable on NFS but instant on
  # local storage; polling is reliable everywhere but has a 5s delay.
  #
  # -- Why these loops are written so defensively (kubestellar/hive#5730) ------
  #
  # This file runs under `set -e`, and a `( ... ) &` subshell INHERITS it. One
  # non-zero command in a guard body therefore does not merely skip a repair, it
  # terminates that guard permanently for the life of the container. A `while
  # inotifywait ...; do` is exempt from `set -e` only in its CONDITION; the body
  # is not.
  #
  # That is not theoretical. Measured on a live standalone hive nine hours after
  # boot (2026-09-02): of the four inotify guards, .copilot, .codex and .gemini
  # were still running as root and the .claude one was gone — and the polling
  # guard was gone too. The two dead loops were exactly the two that walked
  # /data/home/.claude (161 MB, 8413 entries on that hive) with `chmod -R`.
  # Claude Code writes into that tree constantly (history.jsonl,
  # projects/*.jsonl, file-history/), and `chmod -R` returns non-zero the moment
  # an entry vanishes mid-walk, which under `set -e` ends the subshell. `-qq`
  # and `2>/dev/null` then erased the evidence, so the guard that keeps ONE
  # operator login serving the whole fleet was simply absent, silently, while
  # every agent but one dropped to a login prompt.
  #
  # Three rules follow, and every guard below obeys them:
  #   1. No command in a loop body may be able to fail — `|| true` on each.
  #   2. A watcher that exits is logged and restarted with backoff, never
  #      treated as "this guard is finished".
  #   3. Do not re-walk a churning multi-hundred-megabyte tree on every write.
  #      The credential is what must be reopened instantly; the recursive sweep
  #      belongs on the slow cycle, where a churn failure costs one cycle.
  #
  # The functions between the markers below are extracted and executed verbatim
  # by src/deploy/test_entrypoint_perm_guard.sh — keep them self-contained.
  #
  # >>> hive perm guard functions

  # hive_fix_shared_credential FILE — reopen one shared CLI credential to the
  # node group. This is what the guards exist for: the CLIs rewrite these files
  # 0600 as whichever agent UID refreshed the token, and every OTHER agent
  # reaching the shared home through the `node` group is then locked out of a
  # credential that is otherwise perfectly healthy — live access token, valid
  # refresh grant, and a watchdog reporting an expired login that no re-login
  # can fix.
  #
  # Group READ, not g+rwX: the CLIs replace the file by temp-file-and-rename in
  # a group-writable directory, so no agent needs write on the file itself, and
  # this is an OAuth token. The chown restores dev ownership as well, because
  # that is the invariant the in-process Go permissions watcher depends on — it
  # runs as dev after the privilege drop and can only chmod what dev owns.
  #
  # Both single-file repairs go through hive_fix_shared_file, which acts only
  # on a regular file inside a regular directory: chmod and chown (without -h)
  # act on whatever a path resolves to, and these directories are writable by
  # every agent uid. The invariant is that a root-run repair never changes the
  # mode or owner of anything an agent uid could have pointed the path at.
  hive_fix_shared_credential() {
    hive_fix_shared_file "$1" g+r
    return 0
  }

  # hive_fix_copilot_config — copilot rewrites config.json 0600 on refresh.
  hive_fix_copilot_config() {
    hive_fix_shared_file /data/home/.copilot/config.json 660
    return 0
  }

  # hive_fix_shared_file PATH MODE — chmod MODE and chown dev:node the regular
  # file at PATH. Nothing is done when PATH is absent. When PATH or its
  # directory is anything other than a regular file in a regular directory,
  # nothing is done either, and a WARN is logged once per path per guard
  # process (HIVE_PERM_GUARD_REFUSED is that process's memory of it).
  #
  # The `[ -L ]` tests are the decision; the find runs the chmod and chown
  # from the same enumeration (`-type f` never matches a link) and `chown -h`
  # never follows, so the time between the check and each action is as short
  # as the shell can make it. The sticky bit set on the shared dot-dirs at
  # boot is what keeps a dev-owned entry from being swapped out from under it.
  hive_fix_shared_file() {
    _p="$1"; _m="$2"
    _dir="${_p%/*}"; _base="${_p##*/}"
    if [ -d "$_dir" ] && ! [ -L "$_dir" ] && [ -f "$_p" ] && ! [ -L "$_p" ]; then
      find "$_dir" -maxdepth 1 -name "$_base" -type f ! -type l -exec chmod "$_m" {} + -exec chown -h dev:node {} + 2>/dev/null || true
      return 0
    fi
    # Absent (and not a dangling link): nothing to repair, nothing to say.
    if ! [ -e "$_p" ] && ! [ -L "$_p" ]; then
      return 0
    fi
    case " ${HIVE_PERM_GUARD_REFUSED:-} " in
      *" $_p "*) ;;
      *)
        HIVE_PERM_GUARD_REFUSED="${HIVE_PERM_GUARD_REFUSED:-} $_p"
        echo "[entrypoint] WARN: perm guard: $_p is not a regular file in a regular directory; left untouched" >&2
        ;;
    esac
    return 0
  }

  # The tree repair used to be three independent walks: chmod every entry,
  # then g+s every directory, then `chown dev:node` every entry (#9226). An
  # entry an agent created after the chmod walk had passed its directory but
  # before the chown walk reached it was chowned WITHOUT having been chmodded:
  # a copilot session file the agent had just created owner-only
  # (hive-sec-check, 0600) became dev-owned 0600, and its own creator -- no
  # longer the owner, not granted by the group -- got EACCES appending to it
  # until a later chmod. The in-process Go watcher (fixEntry) is no reliable
  # backstop: it chmods only entries dev owns, never an agent-owned one, and
  # does so from an unbounded 10s walk of the same tree. On the hourly
  # unbounded pass each walk takes minutes over a large .copilot/session-state,
  # so the window was minutes wide, and the failed append is a failed
  # `session.send`, not just lost telemetry.
  #
  # Two changes close it, in hive_fix_walk below:
  #   1. Agent-owned entries are never re-owned. Handing an agent's file to dev
  #      is what turned a transient mode gap into a lock-out of its creator;
  #      the group (node) plus g+rw is all any peer needs. Non-root entries are
  #      only regrouped to node, keeping their owner -- the same rule the Go
  #      watcher applies (fixEntry: uid 0 -> dev, otherwise keep the uid).
  #   2. One find enumeration feeds both chmod and chown, so an entry created
  #      mid-sweep is either in the batch (and chmodded first) or not touched.
  #
  # hive_fix_regroup_sh — batch script for non-root entries: chmod MODE,
  # regroup to node, chmod MODE again, over the whole batch. No ownership
  # changes here, so a chmod failing for one entry cannot lock anyone out, and
  # batching keeps the walk to one `sh` per few thousand entries. The trailing
  # chmod makes a path whose inode an agent replaced by rename mid-batch end
  # group-writable anyway. `exit 0`: a batch failure is not the guard's.
  hive_fix_regroup_sh() {
    # shellcheck disable=SC2016
    printf '%s' 'm=$1; shift; chmod "$m" "$@" 2>/dev/null; chown -h :node "$@" 2>/dev/null; chmod "$m" "$@" 2>/dev/null; exit 0'
  }

  # hive_fix_reown_sh — script for ROOT-owned entries, the only ones handed to
  # dev (dev is the Go watcher's uid, and root-owned files lock every agent
  # out). Per entry and gated: chown runs only after that entry's chmod
  # succeeded, so an ownership transfer never produces an owner-only dev file.
  # Root-owned entries are rare, so the per-entry cost is negligible.
  hive_fix_reown_sh() {
    # shellcheck disable=SC2016
    printf '%s' 'm=$1; shift; for p; do chmod "$m" "$p" 2>/dev/null && chown -h dev:node "$p" 2>/dev/null && chmod "$m" "$p" 2>/dev/null; done; exit 0'
  }

  # hive_fix_walk DIR [FIND_TESTS...] — one find walk over DIR (restricted by
  # FIND_TESTS, e.g. `-mmin -10`): directories get g+rwxs, everything else
  # g+rwX; root-owned entries go to hive_fix_reown_sh, all others to
  # hive_fix_regroup_sh.
  #
  # Symlinks present when find enumerates are skipped: chmod dereferences the
  # path it is given, and agents can create links in these trees, so passing a
  # link through would have root group-open its target. This is not a full
  # no-follow guarantee -- chmod has no no-follow form, so an entry an agent
  # swaps for a link between enumeration and the chmod is still followed (the
  # same window `chmod -R` has). `chown -h` never follows.
  #
  # The shared Claude settings.json is excluded: it carries hooks and
  # apiKeyHelper, so it is hive-owned and never group-writable (#17059). The
  # manager verifies and tightens it before every claude launch.
  hive_fix_walk() {
    [ -d "$1" ] || return 0
    _walk_root="$1"; shift
    _regroup_sh="$(hive_fix_regroup_sh)"
    _reown_sh="$(hive_fix_reown_sh)"
    find "$_walk_root" ! -type l ! -path /data/home/.claude/settings.json "$@" \( -type d -uid 0 -exec sh -c "$_reown_sh" sh g+rwxs {} + -o -type d -exec sh -c "$_regroup_sh" sh g+rwxs {} + -o -uid 0 -exec sh -c "$_reown_sh" sh g+rwX {} + -o -exec sh -c "$_regroup_sh" sh g+rwX {} + \) 2>/dev/null || true
    return 0
  }

  # hive_fix_tree DIR — the recursive sweep, for trees that do not churn under
  # an active CLI. Every arm is `|| true`: a walk over a live tree returns
  # non-zero whenever an entry vanishes mid-walk, and that must cost one sweep,
  # never the guard.
  hive_fix_tree() {
    hive_fix_walk "$1"
    return 0
  }

  # hive_fix_tree_recent DIR MINUTES — the same repair as hive_fix_tree, but
  # only for entries modified in the last MINUTES.
  #
  # hive_fix_tree is O(everything ever created), and the shared CLI dot-dirs are
  # not bounded: .copilot/session-state gains a directory per CLI invocation for
  # every agent on the spoke. Measured on a live spoke, the full sweep of
  # /data/home/.copilot took 75s at 970 session directories -- and that spoke had
  # reached 9,449, where the same sweep runs ~12 minutes against a 5-minute
  # cycle. A repair pass that cannot finish within its own period is not a
  # repair pass: newly created files stay group-unwritable for as long as the
  # backlog takes, and because agent UIDs differ (hive-scanner, hive-sec-check,
  # ...) while the CLI creates files under a 022 umask, peers get EACCES on each
  # other's session files the whole time. That is the failure this bounds.
  #
  # Only new entries can be wrong, so scoping the repair to recent mtimes costs
  # nothing in coverage: same spoke, same moment, the bounded pass took 6s and
  # found 2 entries to fix. hive_fix_full_cycle still runs the unbounded sweep
  # hourly as a backstop for anything a missed window left behind.
  hive_fix_tree_recent() {
    _mins="${2:-10}"
    hive_fix_walk "$1" -mmin -"$_mins"
    return 0
  }

  # hive_fix_claude_instant — the INSTANT path for .claude. Deliberately does
  # not touch the wider tree: that walk was 8413 entries per write event on the
  # hive that produced #5730, and it is what killed this guard. The recursive
  # sweep still happens, on the 5-minute cycle.
  hive_fix_claude_instant() {
    hive_fix_shared_credential /data/home/.claude/.credentials.json
    if [ -d /data/home/.claude ] && ! [ -L /data/home/.claude ]; then
      chmod g+rwx /data/home/.claude 2>/dev/null || true
    fi
    return 0
  }

  hive_fix_codex_instant() { hive_fix_tree /data/home/.codex; }

  # agy writes antigravity-oauth-token and cache/onboarding.json 0600 owned by
  # the agent that refreshed them, which locks every other agent UID out of
  # shared CLI state. Re-opening them to the node group is what makes ONE agy
  # login and onboarding state serve the fleet instead of one copy per agent.
  #
  # Credential first and NO tree walk, for the same reason the .claude instant
  # path has none. The guard watches antigravity-cli itself, non-recursively,
  # so agy's churny brain/ tree cannot make every event re-walk thousands of
  # directories (#8712). The recursive sweep stays on the 5-minute cycle.
  hive_fix_gemini_instant() {
    hive_fix_shared_credential /data/home/.gemini/antigravity-cli/antigravity-oauth-token
    hive_fix_shared_credential /data/home/.gemini/antigravity-cli/cache/onboarding.json
    for _d in /data/home/.gemini /data/home/.gemini/antigravity-cli /data/home/.gemini/antigravity-cli/cache; do
      if [ -d "$_d" ] && ! [ -L "$_d" ]; then
        chmod g+rwx "$_d" 2>/dev/null || true
      fi
    done
    return 0
  }

  # hive_fix_credentials_fast — the 5s polling path. Bounded and cheap: the
  # files a CLI rewrites owner-only on token/session refresh, and no tree walk
  # at all. This is the backstop that would have repaired #5730 and #8713
  # within five seconds.
  hive_fix_credentials_fast() {
    hive_fix_copilot_config
    hive_fix_shared_credential /data/home/.claude/.credentials.json
    hive_fix_shared_credential /data/home/.gemini/antigravity-cli/antigravity-oauth-token
    hive_fix_shared_credential /data/home/.gemini/antigravity-cli/cache/onboarding.json
    return 0
  }

  hive_fix_slow_cycle() {
    hive_fix_credentials_fast
    for _t in /data/home/.cache /data/home/.copilot /data/home/.claude /data/home/.codex /data/home/.gemini /data/home/.bob; do
      hive_fix_tree_recent "$_t" 10
    done
    return 0
  }

  # hive_fix_full_cycle — the unbounded sweep, as an hourly backstop.
  #
  # The 5-minute cycle only repairs recent mtimes, so anything written during a
  # window the poller missed (a restart, a watcher that died, a clock jump)
  # would otherwise stay broken until its session is pruned. Running the full
  # sweep hourly bounds that exposure without paying its cost every 5 minutes.
  hive_fix_full_cycle() {
    for _t in /data/home/.cache /data/home/.copilot /data/home/.claude /data/home/.codex /data/home/.gemini /data/home/.bob; do
      hive_fix_tree "$_t"
    done
    return 0
  }

  # hive_watch_once DIR EVENTS RECURSE — block until DIR changes, then return.
  # RECURSE is "-r" to watch subdirectories too, "" for the directory alone.
  # HIVE_WATCH_ERROR receives stderr when inotifywait fails.
  #
  # The depth matters, and getting it wrong is invisible (hivecommons/hive
  # #5734). `inotifywait` without -r reports events only for entries DIRECTLY
  # inside the watched directory, so a nested credential needs either a bounded
  # direct watch on its parent or recursion. agy's token parent is
  # antigravity-cli; watching that directory directly avoids the churny brain/
  # subtree that made the old recursive .gemini guard crash-loop (#8712).
  #
  # Recursion is per-guard, not the default: .claude is 161 MB and 8413 entries
  # on a working hive, and watching it recursively would cost a watch per
  # subdirectory for a credential that sits at the top level anyway.
  hive_watch_once() {
    HIVE_WATCH_ERROR=""
    if [ -n "$3" ]; then
      if HIVE_WATCH_ERROR="$(inotifywait -qq -r -e "$2" "$1" 2>&1)"; then
        return 0
      fi
    else
      if HIVE_WATCH_ERROR="$(inotifywait -qq -e "$2" "$1" 2>&1)"; then
        return 0
      fi
    fi
    return 1
  }

  # hive_guard_forever LABEL DIR EVENTS BODY_FN [RECURSE] — run BODY_FN every
  # time DIR changes, forever. Restarts the watcher when it exits (rule 2)
  # instead of letting the loop end, which is exactly what a bare
  # `while inotifywait; do` does the first time inotifywait returns non-zero:
  # exits, silently, for good. RECURSE is "-r" for a guard whose credential
  # lives below the watched directory.
  hive_guard_forever() {
    _label="$1"; _dir="$2"; _events="$3"; _body="$4"; _recurse="${5:-}"
    _backoff=1
    while true; do
      if hive_watch_once "$_dir" "$_events" "$_recurse"; then
        _backoff=1
        "$_body" || true
        continue
      fi
      # inotifywait failed (watch limit, the directory went away, a signal).
      # Say so — the silence here is what made #5730 undiagnosable — then repair
      # once and try again, so a hive with no working inotify at all is still
      # served by this loop rather than only by the 5s poller.
      _why=""
      [ -z "$HIVE_WATCH_ERROR" ] || _why=": $HIVE_WATCH_ERROR"
      echo "[entrypoint] WARN: perm guard '$_label' watcher exited on $_dir${_why}; repairing and retrying in ${_backoff}s"
      "$_body" || true
      sleep "$_backoff" || true
      [ "$_backoff" -ge 60 ] || _backoff=$((_backoff * 2))
    done
  }
  # <<< hive perm guard functions

  if command -v inotifywait >/dev/null 2>&1; then
    hive_guard_forever copilot /data/home/.copilot/ close_write,moved_to hive_fix_copilot_config &
    hive_guard_forever claude /data/home/.claude/ close_write,moved_to,create hive_fix_claude_instant &
    hive_guard_forever codex /data/home/.codex/ close_write,moved_to,create hive_fix_codex_instant &
    hive_guard_forever gemini /data/home/.gemini/antigravity-cli/ close_write,moved_to,create hive_fix_gemini_instant &
    echo "[entrypoint] inotify perm guard active (copilot + claude + codex + gemini)"
  fi
  (
    CYCLE=0
    SWEEP=0
    while true; do
      # Fast cycle every 5s: the credential files a CLI rewrites owner-only on a
      # token refresh. Cheap and bounded — no tree walk on this path.
      hive_fix_credentials_fast
      # Slow cycle: sweep the shared dot-dirs every 5 min (new dirs from agents)
      CYCLE=$((CYCLE + 1))
      if [ "$CYCLE" -ge 60 ]; then
        hive_fix_slow_cycle
        CYCLE=0
        # Full unbounded sweep every 12th slow cycle (hourly) as a backstop.
        SWEEP=$((SWEEP + 1))
        if [ "$SWEEP" -ge 12 ]; then
          hive_fix_full_cycle
          SWEEP=0
        fi
      fi
      sleep 5 || true
    done
  ) &
  echo "[entrypoint] polling perm guard active (credentials 5s, tree sweep 5m)"
  echo "[entrypoint] CLI config: /data/home (shared, group-writable for agent UIDs)"

  # Write .bashrc for agent shells. GH_TOKEN is NOT exported here — gh-wrapper.sh
  # injects the token at call time, avoiding exposure in shell env / transcripts.
  # Point agent shells (git/curl, which also go through the MITM proxy) at the
  # COMBINED bundle (public roots + proxy CA) the entrypoint builds before the Go
  # launch. Falling back to the proxy CA alone if the combined bundle isn't there
  # yet keeps proxied HTTPS working; the combined bundle is strictly safer because
  # it also trusts real public roots for any non-proxied endpoint (advisory mode).
  # Root writes this file into a directory every agent uid can write to, so
  # it is only ever written when the path is absent or already a regular file.
  if [ -L /data/home/.bashrc ]; then
    echo "[entrypoint] WARN: /data/home/.bashrc is not a regular file; left untouched"
  else
  cat > /data/home/.bashrc <<'BASHRC' 2>/dev/null || true
# Hive agent shell environment
if [ -f /data/proxy-ca-bundle.pem ]; then
  export SSL_CERT_FILE=/data/proxy-ca-bundle.pem
else
  export SSL_CERT_FILE=/data/proxy-ca.pem
fi
# The image ships Go at /usr/local/go/bin but /etc/profile resets PATH to the
# Debian default, so agent shells lose it — and agents then report "no Go
# toolchain" when asked to run tests.
case ":$PATH:" in *:/usr/local/go/bin:*) ;; *) export PATH="$PATH:/usr/local/go/bin" ;; esac
BASHRC
  chmod 644 /data/home/.bashrc 2>/dev/null || true
  # Written by root via `cat >` above, so it is created root:root. Hand it to
  # dev at the point of creation (#5369): the recursive /data chown is guarded
  # off on every normal boot and cannot be relied on to fix it later.
  chown -h dev:node /data/home/.bashrc 2>/dev/null || true
  fi
  # Login shells (tmux default-command) read ~/.profile, not ~/.bashrc — chain
  # them so both shell flavors get the same environment.
  if [ ! -f /data/home/.profile ] && ! [ -L /data/home/.profile ]; then
    # shellcheck disable=SC2016
    printf '[ -f "$HOME/.bashrc" ] && . "$HOME/.bashrc"\n' > /data/home/.profile 2>/dev/null || true
    chmod 644 /data/home/.profile 2>/dev/null || true
    # Same as .bashrc above — created by root, so hand it over here (#5369).
    chown -h dev:node /data/home/.profile 2>/dev/null || true
  fi

  # ── #5369: targeted post-phase ownership sweep ────────────────────────
  # Everything the root phase creates under /data has now been created. Hand
  # the closed list of those paths (HIVE_DATA_ROOT_PHASE_PATHS, defined at the
  # top of this script) to the runtime user by NAME.
  #
  # This is what restores the invariant the DATA_OWNER guard turned into a
  # boot-time snapshot. It is NOT a substitute for the guard and does not
  # weaken it: the guard still prevents the recursive walk over an NFS PVC,
  # and this sweep is deliberately non-recursive over a fixed list so its cost
  # does not scale with the size of the volume.
  #
  # Most sites above already chown at the point of creation, and this sweep
  # skips anything already dev-owned — so on a steady-state boot it is a
  # handful of stat() calls and nothing else. It is the backstop for the site
  # that forgets, which is the failure mode #5369 is actually about.
  hive_sweep_root_phase_paths

  # ── Per-agent UID isolation ──────────────────────────────────────────
  # Extract agent names from config + pack YAML, create system users,
  # write UID map, and set up iptables to force all outbound :443
  # through the MITM proxy (so agents can't bypass it via unset HTTPS_PROXY).
  HIVE_CONFIG="${HIVE_CONFIG:-/etc/hive/hive.yaml}"
  HIVE_UID_BASE=2001
  PROXY_UID=1001

  # Collect agent names from hive.yaml (map keys, plus replica names) and
  # pack YAML (list items).
  AGENT_NAMES=""
  if [ -f "$HIVE_CONFIG" ]; then
    AGENT_NAMES=$(hive_collect_agent_names "$HIVE_CONFIG" 2>/dev/null) || true
  fi

  # The Quorum child process (meetings) parses untrusted input — Opus and
  # DAVE frames, Discord gateway events — so under per-agent UID isolation it
  # runs as its own user, never the hive uid (#27635, problem 1 of #27251).
  # Like the reviewer turn CLI's identity it is a fixed UID-map identity with
  # no workspace and no token group; unlike an agent it also gets a private
  # group (shared with nothing else) that its runtime directory carries, so
  # the secret files hive writes there are readable by the Quorum user alone.
  # Provisioned only when meetings are enabled: the user costs nothing but an
  # idle uid otherwise, and every way meetings can be turned on (hive.yaml,
  # the durable runtime copy, the dashboard overlay, HIVE_MEETINGS_ENABLED)
  # goes through a restart, which re-runs this script.
  QUORUM_IDENTITY="hive-quorum"
  QUORUM_PROVISION=false
  # HIVE_MEETINGS_ENABLED accepts what the runtime's env parser accepts
  # (1/true/yes/on, case-insensitive).
  case "$(printf '%s' "${HIVE_MEETINGS_ENABLED:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on) QUORUM_MEETINGS_ENV=true ;;
    *) QUORUM_MEETINGS_ENV=false ;;
  esac
  if [ "$QUORUM_MEETINGS_ENV" = "true" ] || hive_meetings_enabled; then
    if [ -n "$AGENT_NAMES" ] && ! printf '%s\n' "$AGENT_NAMES" | grep -qxF "$QUORUM_IDENTITY"; then
      AGENT_NAMES=$(printf '%s\n%s\n' "$AGENT_NAMES" "$QUORUM_IDENTITY" | sed '/^$/d')
      QUORUM_PROVISION=true
    fi
  fi

  # Pre-cleanup: remove stale workspace artifacts from agent dirs.
  # Runs in BACKGROUND to avoid blocking startup — on slow CephFS with many
  # dirs, sequential rm -rf can exceed the startup probe timeout (10 min),
  # causing a livelock where the container restarts before cleanup finishes.
  # The Go binary's workspace_cleanup.go handles ongoing cleanup at runtime.
  WORKSPACE_MAX_AGE_SECS=7200
  if [ -d "${agentWorkspaceRoot:-}" ] 2>/dev/null || [ -d /data/agents ]; then
    _CLEANUP_ROOT="${agentWorkspaceRoot:-/data/agents}"
    (
      _CLEANUP_DIRS=0
      _CLEANUP_FILES=0
      _NOW=$(date +%s)
      for _agent_dir in "$_CLEANUP_ROOT"/*/; do
        [ -d "$_agent_dir" ] || continue
        _agent_base=$(basename "$_agent_dir")
        for _entry in "$_agent_dir"*; do
          [ -e "$_entry" ] || continue
          _entry_name=$(basename "$_entry")
          case "$_entry_name" in .cache|.config|.npm-cache|bin|beads.json|stats.json|.*) continue ;; esac
          _MTIME=$(stat -c '%Y' "$_entry" 2>/dev/null || echo "$_NOW")
          _AGE=$((_NOW - _MTIME))
          if [ "$_AGE" -gt "$WORKSPACE_MAX_AGE_SECS" ]; then
            if [ -d "$_entry" ]; then
              echo "[entrypoint] bg-cleanup: removing dir ${_agent_base}/${_entry_name}"
              rm -rf "$_entry" 2>/dev/null && _CLEANUP_DIRS=$((_CLEANUP_DIRS + 1))
            else
              rm -f "$_entry" 2>/dev/null && _CLEANUP_FILES=$((_CLEANUP_FILES + 1))
            fi
          fi
        done
      done
      echo "[entrypoint] bg-cleanup: done — removed $_CLEANUP_DIRS dirs, $_CLEANUP_FILES files"
    ) &
    echo "[entrypoint] Pre-cleanup: started in background (PID $!)"
  fi

  if [ -n "$AGENT_NAMES" ]; then
    echo "[entrypoint] Creating per-agent users for UID isolation..."
    mkdir -p /var/run/hive /data/.hive
    export HIVE_UID_BASE PROXY_UID AGENT_NAMES
    if ! AGENT_UID_LINES="$(hive_build_uid_map)"; then
      echo "[entrypoint] WARN: Failed to build UID map"
      AGENT_UID_LINES=""
    fi
    export AGENT_UID_LINES
    # Quorum's own user (#27635): the identity was folded into AGENT_NAMES so
    # the UID map allocates and keeps a uid for it, but it is NOT an agent —
    # no workspace, no token cache, no agent dir — so its line is taken out
    # of the per-agent loop below and provisioned here instead. The private
    # group is what keeps Quorum's secret files (Discord bot token, Vexa
    # tenant key, transcription and TTS tokens) readable by the Quorum user
    # alone: hive (dev) writes them as the directory's owner, and the setgid
    # bit on the runtime directory puts them in the group only the Quorum
    # user holds — the same shape as the per-agent token caches, whose group
    # is the one agent's alone.
    if [ "$QUORUM_PROVISION" = "true" ]; then
      QUORUM_UID=$(printf '%s\n' "$AGENT_UID_LINES" | awk -F '\t' -v n="$QUORUM_IDENTITY" '$1 == n { print $2 }')
      AGENT_UID_LINES=$(printf '%s\n' "$AGENT_UID_LINES" | awk -F '\t' -v n="$QUORUM_IDENTITY" '$1 != n')
      if [ -n "$QUORUM_UID" ]; then
        hive_ensure_agent_user "$QUORUM_IDENTITY" "$QUORUM_UID"
        QUORUM_GROUP="hive-${QUORUM_IDENTITY}"
        if ! getent group "$QUORUM_GROUP" >/dev/null 2>&1; then
          if ! groupadd_err="$(groupadd --system "$QUORUM_GROUP" 2>&1)"; then
            echo "[entrypoint] ERROR: could not create group ${QUORUM_GROUP} (${groupadd_err}); Quorum cannot run as its own user"
          fi
        fi
        # Runtime dir: dev-owned, setgid Quorum group, world closed, so the
        # secrets dev writes carry that group; the Go supervisor refuses a
        # directory that lost this shape. NOT under /var/run/hive: the ttyd
        # socket keeps that 0700 dev, so Quorum could not reach it (#27808).
        mkdir -p /var/run/hive-quorum /var/run/hive-quorum-home
        chown "dev:${QUORUM_GROUP}" /var/run/hive-quorum 2>/dev/null || true
        chmod 2770 /var/run/hive-quorum 2>/dev/null || true
        # HOME for the child: the Quorum user's alone (su-exec resets HOME
        # from passwd, so hive passes this one explicitly).
        chown "hive-${QUORUM_IDENTITY}:${QUORUM_GROUP}" /var/run/hive-quorum-home 2>/dev/null || true
        chmod 0700 /var/run/hive-quorum-home 2>/dev/null || true
        echo "[entrypoint] Quorum user: hive-${QUORUM_IDENTITY} (UID ${QUORUM_UID}, group ${QUORUM_GROUP})"
      fi
    fi
    printf '%s\n' "$AGENT_UID_LINES" | while IFS="$(printf '\t')" read -r agent_name AGENT_UID; do
      [ -z "$agent_name" ] && continue
      [ -n "$AGENT_UID" ] || continue
      if hive_agent_name_reserved "$agent_name"; then
        echo "[entrypoint] ERROR: agent name ${agent_name} is reserved (hive-${agent_name} is a system user or group); not provisioning it, rename the agent"
        continue
      fi
      hive_ensure_agent_user "$agent_name" "$AGENT_UID"
      mkdir -p "/data/agents/${agent_name}"
      hive_reown_agent_paths_if_needed "$agent_name" "$AGENT_UID"
      # Invalidate a stale/incomplete marker synchronously, then leave the
      # recursive work to the background migration. Manager.Start waits for
      # this protected marker before the agent can enter its tree.
      # #20162: the dir's group is part of "current", matching the worker's
      # skip test. A re-grouped tree (pod fsGroup gid, not node) drops the
      # marker here so the agent is held until the background regroup finishes
      # instead of running beside it and creating entries mid-walk.
      AGENT_DIR_OWNER=$(stat -c '%u' "/data/agents/${agent_name}" 2>/dev/null || echo "0")
      AGENT_DIR_GROUP=$(stat -c '%G' "/data/agents/${agent_name}" 2>/dev/null || true)
      AGENT_ISOLATION_MARKER=$(hive_uid_isolation_marker_path "$AGENT_UID")
      AGENT_ISOLATION_EXPECTED="${HIVE_UID_ISOLATION_REVISION}:${AGENT_UID}"
      if [ "$AGENT_DIR_OWNER" != "$AGENT_UID" ] \
         || [ "$AGENT_DIR_GROUP" != node ] \
         || ! hive_uid_isolation_marker_matches "$AGENT_ISOLATION_MARKER" "$AGENT_ISOLATION_EXPECTED"; then
        rm -f "$AGENT_ISOLATION_MARKER" 2>/dev/null || true
      fi
      # Ensure agent dirs are group-writable so the dev user (same node group)
      # can clean up stale workspaces at runtime without root privileges.
      if [ -d "/data/agents/${agent_name}" ] && ! [ -L "/data/agents/${agent_name}" ]; then
        chmod g+rwX "/data/agents/${agent_name}" 2>/dev/null || true
      fi
      if [ -d "/data/beads/${agent_name}" ] && ! [ -L "/data/beads/${agent_name}" ]; then
        BEAD_DIR_OWNER=$(stat -c '%u' "/data/beads/${agent_name}" 2>/dev/null || echo "0")
        if [ "$BEAD_DIR_OWNER" != "$AGENT_UID" ]; then
          chown -R "hive-${agent_name}:node" "/data/beads/${agent_name}" 2>/dev/null || true
        fi
      fi
      # ── Per-agent GitHub App token cache file ────────────────────────
      # The hive binary runs as dev (UID 1001) after privilege drop and CANNOT
      # chown — an unprivileged process cannot give a file away to another UID
      # without CAP_CHOWN, and capabilities are deliberately restricted here
      # (the same container already fails NET_ADMIN for iptables above). So the
      # runtime write path must never call chown. We pre-create the cache file
      # HERE, as root, with the final ownership and mode:
      #
      #   owner = dev  (UID 1001)      -> hive can rewrite it in place, no chown
      #   group = hive-<agent>         -> ONLY this agent can read it
      #   mode  = 0640                 -> owner rw, group r, world none
      #
      # The group MUST be a per-agent private group. The agent users are all in
      # the shared "node" group (gid 1000), so group-node would let EVERY agent
      # read EVERY other agent's scoped token — exactly the cross-agent leak the
      # per-agent token exists to prevent. groupadd + usermod -aG gives each
      # agent a private group it is the only member of, while leaving "node" as
      # its primary group so nothing else about the agent's access changes.
      #
      # dev deliberately does NOT join these groups: it writes as the file
      # OWNER, so it needs no group membership. That keeps dev out of every
      # agent's private group and avoids N usermod calls.
      #
      # gids are auto-allocated by `groupadd --system` rather than derived from
      # the agent UID. A derived gid (e.g. uid+1000) can collide with an
      # existing group; letting groupadd pick from the system range cannot.
      #
      # Verified in ghcr.io/hivecommons/hive:v2-latest: dev writes in place OK,
      # the owning agent reads its own token OK, and a second agent gets
      # EACCES on the first agent's token.
      AGENT_TOKEN_GROUP="hive-${agent_name}"
      if ! getent group "$AGENT_TOKEN_GROUP" >/dev/null 2>&1; then
        if ! groupadd_err="$(groupadd --system "$AGENT_TOKEN_GROUP" 2>&1)"; then
          echo "[entrypoint] ERROR: could not create group ${AGENT_TOKEN_GROUP} (${groupadd_err}): ${agent_name} cannot read its token"
        fi
      fi
      usermod -aG "$AGENT_TOKEN_GROUP" "hive-${agent_name}" 2>/dev/null || true
      AGENT_TOKEN_FILE="/var/run/hive-metrics/agent-tokens/gh-token-${agent_name}.cache"
      # Create empty (never seeded with a value) — hive fills it at launch.
      # touch is idempotent across restarts; chown/chmod re-assert the contract
      # unconditionally in case a previous image left the file mis-owned.
      touch "$AGENT_TOKEN_FILE" 2>/dev/null || true
      chown "dev:${AGENT_TOKEN_GROUP}" "$AGENT_TOKEN_FILE" 2>/dev/null || true
      chmod 640 "$AGENT_TOKEN_FILE" 2>/dev/null || true
      hive_reown_agent_token_caches_if_needed "$agent_name" "$AGENT_TOKEN_GROUP"
      echo "[entrypoint] Agent token cache: ${AGENT_TOKEN_FILE} (dev:${AGENT_TOKEN_GROUP} 0640)"
      echo "[entrypoint] Agent user: hive-${agent_name} (UID ${AGENT_UID})"
    done

    # Write uid-map.json using python for proper JSON

    # This returns immediately. The root child keeps the capabilities needed
    # for chown/chmod while the re-exec below drops PID 1 to dev and starts the
    # HTTP server. Per-agent launches are held on the markers written here.
    hive_start_uid_isolation_migration

    # Set up iptables: redirect all outbound :443 to the MITM proxy port,
    # except traffic from the proxy itself (UID 1001 / dev user).
    #
    # ── Fail-closed egress enforcement (security-critical: audit F5, CWE-693) ──
    # The ACMM capability model's binding control is FORCED egress: agents hold
    # tier-scoped tokens, but the *forced* redirect of outbound :443 to the MITM
    # proxy is what actually confines a raw token to the proxy's policy. If that
    # redirect is not established (iptables missing, or NET_ADMIN unavailable),
    # an agent holding a raw token can reach api.github.com directly and the
    # entire capability model degrades to advisory-only — a fail-OPEN control.
    #
    # Therefore: a failure to establish the redirect is FATAL by default. The
    # container refuses to start rather than run with unenforced egress. The
    # ONLY escape hatch is an EXPLICIT operator opt-in via
    # HIVE_PROXY_ADVISORY_OK=true, for deliberate advisory deployments (local
    # dev, platforms without NET_ADMIN). We never silently continue.
    PROXY_PORT=18443
    PROXY_ADVISORY_OK="${HIVE_PROXY_ADVISORY_OK:-false}"
    _iptables_ok=false
    _ipt_err_log="${HIVE_IPTABLES_ERR_LOG:-/var/run/hive/hive-ipt-err.log}"
    # Set by the extension preflight below when a REQUIRED netfilter match or
    # target is not loadable on this node. Read by the FATAL branch at the end
    # of the gate so the operator gets ONE line naming the kernel module rather
    # than exit 4 at whichever append happened to be first (#6003).
    _ipt_missing_modules=""

    hive_iptables_error_text() {
      _hive_ipt_err_text="$(cat "$1" 2>/dev/null || true)"
      [ -n "$_hive_ipt_err_text" ] || _hive_ipt_err_text="no stderr captured"
      printf '%s' "$_hive_ipt_err_text"
      unset _hive_ipt_err_text
    }

    hive_run_iptables_required() {
      _hive_ipt_desc="$1"
      _hive_ipt_err_file="$2"
      shift 2
      if "$@" 2>"$_hive_ipt_err_file"; then
        unset _hive_ipt_desc _hive_ipt_err_file
        return 0
      else
        _hive_ipt_rc=$?
        echo "[entrypoint] ERROR: ${_hive_ipt_desc} failed (exit ${_hive_ipt_rc}): $(hive_iptables_error_text "$_hive_ipt_err_file")" >&2
        unset _hive_ipt_desc _hive_ipt_err_file _hive_ipt_rc
        return 1
      fi
    }

    # HIVE-IPTABLES-SELECT-BEGIN (extracted by test_entrypoint_iptables_backend.sh)
    # hive_select_iptables <table> <binary>... prints the frontend the gate uses.
    #
    # OKE and OpenShift/RHEL9 run the kernel in nft mode, where legacy rules do
    # not land in the table the node consults, so the first installed binary
    # (nft) is kept. The one exception is gVisor (GKE Sandbox), whose netstack
    # has no nftables: only when nft reports exactly that does the search move
    # on, to the first candidate that can list <table> (#28117). Any other
    # failure, such as a busy lock, keeps nft so the gate fails closed on it.
    # If nothing works the first installed binary is printed, so the gate
    # reports its real error. Prints nothing when none is installed.
    # The matched text was observed on runsc release-20261228.0 with iptables
    # 1.8.11 (#28117).
    hive_select_iptables() {
      _hive_sel_table="$1"
      shift
      _hive_sel_first=""
      _hive_sel_found=""
      for _hive_sel_bin in "$@"; do
        command -v "$_hive_sel_bin" >/dev/null 2>&1 || continue
        if _hive_sel_err="$(LC_ALL=C "$_hive_sel_bin" -w 10 -t "$_hive_sel_table" -nL 2>&1 >/dev/null)"; then
          _hive_sel_found="$_hive_sel_bin"
          break
        fi
        if [ -z "$_hive_sel_first" ]; then
          _hive_sel_first="$_hive_sel_bin"
          case "$_hive_sel_err" in
            *"Failed to initialize nft: Protocol not supported"*) ;;
            *) break ;;
          esac
        else
          case "$_hive_sel_bin" in
            *-legacy)
              echo "[entrypoint] WARN: nftables is unsupported here and ${_hive_sel_bin} cannot list the ${_hive_sel_table} table: ${_hive_sel_err} (under gVisor, legacy iptables needs the NET_RAW capability)" >&2
              ;;
          esac
        fi
      done
      printf '%s' "${_hive_sel_found:-$_hive_sel_first}"
      unset _hive_sel_table _hive_sel_first _hive_sel_found _hive_sel_bin _hive_sel_err
    }
    # HIVE-IPTABLES-SELECT-END
    # Plain `iptables` is a symlink to xtables-nft-multi on these images.
    IPT="$(hive_select_iptables nat iptables-nft iptables iptables-legacy)"
    if [ -n "$IPT" ]; then
      echo "[entrypoint] iptables frontend: $IPT"
    fi

    if [ -n "$IPT" ]; then
      hive_flush_iptables_proxy_chain() {
        # Remove any stale hook first, then flush the chain. A failed rebuild
        # must leave no partial HIVE_PROXY ruleset that looks enforcing but
        # redirects nothing.
        while $IPT -t nat -D OUTPUT -j HIVE_PROXY 2>/dev/null; do :; done
        if $IPT -t nat -nL HIVE_PROXY >/dev/null 2>&1; then
          $IPT -t nat -F HIVE_PROXY 2>/dev/null || true
        fi
      }

      # HIVE-EGRESS-PREFLIGHT-BEGIN (extracted by test_entrypoint_xt_module_preflight.sh)
      # ── Netfilter extension preflight (#6003) ─────────────────────────────
      # The two rules the gate CANNOT do without are the :443 REDIRECT (the
      # enforcement itself) and the packet-mark RETURN (the proxy's own
      # self-exemption, the only one that works where xt_owner is absent).
      # Both are kernel EXTENSIONS: iptables happily creates the chain and then
      # fails the individual `-A` with "Extension <x> revision 0 not supported,
      # missing kernel module?" / RULE_APPEND failed (No such file or directory)
      # when the node has not loaded the matching xt_* module.
      #
      # Probe them in a THROWAWAY chain first, so the diagnosis happens before
      # any part of the real ruleset exists. Two properties matter here:
      #
      #   1. The operator gets the module NAME. On 2026-09-04 one RHEL CoreOS
      #      node out of two (fmaas-vllm-d-wv25b-worker-2-4ptps) had neither
      #      xt_owner nor xt_REDIRECT loaded; 17 spokes crashlooped to 77
      #      restarts, and the only clue was exit 4 from an arbitrary append.
      #   2. Nothing half-built is ever installed. A spoke on the HEALTHY node
      #      survived the same append failures with a partial HIVE_PROXY chain
      #      and went MUTE instead of crashing - 104 proxy read timeouts, 34
      #      heartbeat collect timeouts, zero successful collections, no
      #      git_hash reported, so the hub never upgraded it and it ran a stale
      #      image for hours while reporting healthy. A crashloop is visible; a
      #      green-but-unenforced hive is not. Fail loudly, never fail open.
      hive_iptables_probe_extension() {
        # $1 = human label, $2 = xt module name, rest = rule spec fragment.
        _hive_probe_label="$1"
        _hive_probe_module="$2"
        shift 2
        if $IPT -t nat -A HIVE_PROXY_PREFLIGHT "$@" 2>"$_ipt_err_log"; then
          unset _hive_probe_label _hive_probe_module
          return 0
        fi
        echo "[entrypoint] ERROR: netfilter ${_hive_probe_label} unavailable on this node (kernel module ${_hive_probe_module}): $(hive_iptables_error_text "$_ipt_err_log")" >&2
        _ipt_missing_modules="${_ipt_missing_modules}${_ipt_missing_modules:+, }${_hive_probe_module}"
        unset _hive_probe_label _hive_probe_module
        return 1
      }

      # The probe chain is created, used, then unconditionally torn down. It is
      # never hooked into OUTPUT, so it can match no traffic even mid-probe.
      $IPT -t nat -F HIVE_PROXY_PREFLIGHT 2>/dev/null || true
      $IPT -t nat -X HIVE_PROXY_PREFLIGHT 2>/dev/null || true
      if $IPT -w 10 -t nat -N HIVE_PROXY_PREFLIGHT 2>"$_ipt_err_log"; then
        hive_iptables_probe_extension "packet-mark match" "xt_mark" \
          -m mark --mark "$HIVE_PROXY_EGRESS_MARK" -j RETURN || true
        hive_iptables_probe_extension "REDIRECT target" "xt_REDIRECT" \
          -p tcp --dport 443 -j REDIRECT --to-ports "$PROXY_PORT" || true
        # xt_owner is OPTIONAL by design (OpenShift/OVN runs without it and the
        # mark exemption covers the proxy there), so its absence is reported as
        # context on the same operator-facing line but never blocks startup.
        if ! $IPT -t nat -A HIVE_PROXY_PREFLIGHT -m owner --uid-owner 0 -j RETURN 2>/dev/null; then
          echo "[entrypoint] WARN: netfilter owner match unavailable on this node (kernel module xt_owner); the packet-mark exemption will carry the proxy's own egress"
        fi
        $IPT -t nat -F HIVE_PROXY_PREFLIGHT 2>/dev/null || true
        $IPT -t nat -X HIVE_PROXY_PREFLIGHT 2>/dev/null || true
      else
        # Could not even create the probe chain. That is not an extension
        # problem - leave $_ipt_missing_modules empty and let the existing
        # chain-creation retry/reporting path below diagnose it.
        echo "[entrypoint] WARN: could not create preflight chain to probe netfilter extensions: $(hive_iptables_error_text "$_ipt_err_log")"
      fi

      if [ -n "$_ipt_missing_modules" ]; then
        # Make sure nothing from an earlier boot of this container is left
        # installed and looking enforcing, then refuse to start.
        hive_flush_iptables_proxy_chain
        $IPT -t nat -X HIVE_PROXY 2>/dev/null || true
        if [ "$PROXY_ADVISORY_OK" = "true" ]; then
          # Same explicit operator opt-in the rest of the gate honours: the
          # deployment has already declared it accepts unenforced egress. Leave
          # _iptables_ok=false so the ADVISORY-ONLY warning below still fires.
          echo "[entrypoint] WARN: this node's kernel is missing netfilter module(s) required by the forced-egress gate: ${_ipt_missing_modules}. Continuing because HIVE_PROXY_ADVISORY_OK=true - agents can bypass the MITM proxy on this node."
        else
        echo "[entrypoint] FATAL: this node's kernel is missing netfilter module(s) required by the forced-egress gate: ${_ipt_missing_modules}." >&2
        echo "[entrypoint] FATAL: without them the HIVE_PROXY chain would redirect nothing, so agents holding raw tokens could reach the network unproxied while the spoke reported healthy. Refusing to start." >&2
        echo "[entrypoint] FATAL: load the module(s) on this node - the durable fix is a MachineConfig writing an /etc/modules-load.d/ drop-in (for example /etc/modules-load.d/hive-netfilter.conf containing xt_mark, xt_REDIRECT and xt_owner), so they survive a node rebuild; with no node reboot, apply the node-prep DaemonSet src/deploy/k8s/node-prep/hive-netfilter-modules.yaml (see src/docs/net-admin-requirement.md). Until then, taint or label the node so hive pods are not scheduled onto it." >&2
        echo "[entrypoint] FATAL: exiting ${EXIT_NET_ADMIN_REQUIRED} (EX_NOPERM) rather than 1 - see EXIT_NET_ADMIN_REQUIRED near the top of entrypoint.sh." >&2
        exit "$EXIT_NET_ADMIN_REQUIRED"
        fi
      fi
      # HIVE-EGRESS-PREFLIGHT-END

      # Self-exemption uses BOTH owner-UID and packet-mark RETURNs, because the
      # two platforms we run on each support a DIFFERENT one, and a single
      # mechanism is not enough for both:
      #
      #   - OKE: the `-m owner --uid-owner` match works (xt_owner is present) and
      #     is the RELIABLE exemption. The proxy's own upstream :443 dials matched
      #     by UID are RETURNed before the redirect.
      #   - OpenShift/OVN: xt_owner is ABSENT, so the `-m owner` `-A` lines FAIL to
      #     load — but the PACKET MARK (SO_MARK / HIVE_PROXY_EGRESS_MARK, stamped
      #     by the Go proxy's markDialer, exported above) works there and exempts
      #     the proxy's traffic.
      #
      # REGRESSION HISTORY: PR #2678 replaced the working owner-UID exemption with
      # a MARK-ONLY exemption. That was verified only on OpenShift / the heartbeat-only cluster. On the
      # LIVE OKE console hive the SO_MARK did NOT reliably stick on the proxy's
      # outbound sockets, so its OWN :443 to api.github.com hit the REDIRECT rule,
      # looped back into itself (:18443) → EPERM/ECONNREFUSED/EOF → no GitHub App
      # token minting → no repo enumeration → the whole L6 loop went dead
      # (refs #2678, #2674). Restoring the owner-UID RETURNs immediately fixed OKE.
      #
      # FIX: keep ALL THREE exemptions, in order, BEFORE the redirect. Each
      # platform is covered by whichever mechanism works there; neither breaks.
      # The owner `-A` lines are appended DEFENSIVELY with `|| true` so that on a
      # host WITHOUT xt_owner their failure does NOT abort the ruleset or flip the
      # F5 fatal `_iptables_ok` flag — the mark exemption + redirect still
      # establish, and `_iptables_ok=true` is set as long as the chain is built.
      # Chain creation retries with captured stderr and lock-wait. One-shot
      # creation with silenced stderr turned a TRANSIENT netlink/xtables
      # failure into a fail-closed FATAL crash-loop: on 2026-08-13 three
      # spokes sharing one node rolled simultaneously at the daily upgrade
      # window and kept re-colliding in synchronized backoff for three
      # hours (a spoke cluster). Jittered retries break the lockstep; the real
      # iptables error is logged instead of discarded.
      _ipt_chain_ok=false
      _ipt_try=0
      while [ "$_ipt_try" -lt 5 ]; do
        _ipt_try=$((_ipt_try + 1))
        # A leftover chain from a prior partial attempt counts as created —
        # flush it so rule appends below start from a clean slate.
        if $IPT -t nat -nL HIVE_PROXY >/dev/null 2>&1; then
          hive_flush_iptables_proxy_chain
          _ipt_chain_ok=true
          break
        fi
        if $IPT -w 10 -t nat -N HIVE_PROXY 2>"$_ipt_err_log"; then
          _ipt_chain_ok=true
          break
        fi
        echo "[entrypoint] WARN: iptables chain creation attempt ${_ipt_try}/5 failed: $(hive_iptables_error_text "$_ipt_err_log") — retrying"
        sleep $(( _ipt_try * 2 + $$ % 3 ))
      done
      # HIVE-EGRESS-RULESET-V4-BEGIN (extracted by test_entrypoint_egress_ruleset.sh)
      if [ "$_ipt_chain_ok" = "true" ]; then
        # OKE: owner-match exemption (reliable where xt_owner is present).
        # `|| true` keeps a failed append non-fatal on OpenShift (no xt_owner).
        if $IPT -t nat -A HIVE_PROXY -m owner --uid-owner 0 -j RETURN 2>"$_ipt_err_log"; then
          :
        else
          echo "[entrypoint] WARN: optional iptables owner exemption for uid 0 failed: $(hive_iptables_error_text "$_ipt_err_log")"
        fi
        if $IPT -t nat -A HIVE_PROXY -m owner --uid-owner "$PROXY_UID" -j RETURN 2>"$_ipt_err_log"; then
          :
        else
          echo "[entrypoint] WARN: optional iptables owner exemption for proxy uid ${PROXY_UID} failed: $(hive_iptables_error_text "$_ipt_err_log")"
        fi
        # OpenShift/OVN: packet-mark exemption (works with no xt_owner).
        _ipt_rules_ok=true
        if ! hive_run_iptables_required "iptables packet-mark exemption append" "$_ipt_err_log" \
          "$IPT" -t nat -A HIVE_PROXY -m mark --mark "$HIVE_PROXY_EGRESS_MARK" -j RETURN; then
          _ipt_rules_ok=false
        fi
        if [ "$_ipt_rules_ok" = "true" ] && ! hive_run_iptables_required "iptables HTTPS REDIRECT append" "$_ipt_err_log" \
          "$IPT" -t nat -A HIVE_PROXY -p tcp --dport 443 -j REDIRECT --to-ports "$PROXY_PORT"; then
          _ipt_rules_ok=false
        fi
        if [ "$_ipt_rules_ok" = "true" ] && ! hive_run_iptables_required "iptables OUTPUT hook append" "$_ipt_err_log" \
          "$IPT" -t nat -A OUTPUT -j HIVE_PROXY; then
          _ipt_rules_ok=false
        fi
        if [ "$_ipt_rules_ok" = "true" ]; then
          echo "[entrypoint] iptables ($IPT): outbound :443 -> :${PROXY_PORT} (proxy UID ${PROXY_UID} + egress mark ${HIVE_PROXY_EGRESS_MARK} exempt)"
          _iptables_ok=true
          # Update uid-map to record iptables active
          python3 -c "
import json, os
for path in (os.environ.get('HIVE_UID_MAP_PERSISTED', '/data/.hive/uid-map.json'), os.environ.get('HIVE_UID_MAP_RUNTIME', '/var/run/hive/uid-map.json')):
    try:
        with open(path) as f:
            m = json.load(f)
        m['iptables_active'] = True
        with open(path, 'w') as f:
            json.dump(m, f, indent=2)
            f.write('\n')
    except Exception:
        pass
" 2>/dev/null || true
        else
          hive_flush_iptables_proxy_chain
          echo "[entrypoint] ERROR: iptables ruleset incomplete; flushed HIVE_PROXY and left IPv4 forced proxy egress disabled"
        fi
        unset _ipt_rules_ok
      else
        echo "[entrypoint] ERROR: iptables chain creation failed after ${_ipt_try} attempts: $(hive_iptables_error_text "$_ipt_err_log")"
      fi
      # HIVE-EGRESS-RULESET-V4-END
    else
      echo "[entrypoint] ERROR: iptables not found — cannot force proxy egress"
    fi

    # ── IPv6 egress gate (#4319) ────────────────────────────────────────────
    # The redirect above exists ONLY in the IPv4 nat table. On any network that
    # gives the container a global IPv6 address, an agent that resolves an AAAA
    # record reaches :443 over IPv6 and never meets it — a SILENT bypass of the
    # capability model (no ADVISORY-ONLY warning fires, because the IPv4 gate
    # installed successfully). The proxy listens on 127.0.0.1 only
    # (proxy.GitHubProxy listenAddr), so mirroring the REDIRECT with ip6tables
    # could not deliver the traffic anywhere; the IPv6 family is instead CLOSED
    # with a filter-table REJECT carrying the SAME three exemptions — xt_owner
    # and xt_mark are family-agnostic, and SO_MARK (stamped by the Go proxy's
    # markDialer) marks IPv6 packets identically, so the proxy's own upstream
    # dials stay exempt on IPv6-capable networks.
    #
    # REJECT --reject-with tcp-reset rather than DROP: dual-stack clients get an
    # immediate RST and fall back to IPv4 (Happy Eyeballs), landing in the IPv4
    # redirect above, instead of hanging through a timeout on every dial.
    #
    # sysctl net.ipv6.conf.all.disable_ipv6=1 was REJECTED as the mechanism:
    # the image depends on IPv6 loopback internally (the proxy's self-lookup
    # reads /proc/net/tcp6), and /proc/sys is
    # read-only in most container runtimes anyway.
    #
    # A kernel with no IPv6 stack at all (neither /proc/sys/net/ipv6 nor
    # /proc/net/if_inet6) has no IPv6 route to gate; that case passes vacuously
    # rather than failing a container that cannot carry the traffic in the first
    # place. Both are checked because gVisor releases from before July 2026 have
    # an IPv6 stack but no /proc/sys/net/ipv6 (#28117).
    #
    # The SAME reasoning applies one step further in, and the stack-presence
    # check alone does not catch it (#4327 follow-up): a pod can have the IPv6
    # stack compiled in — /proc/sys/net/ipv6 present, ::1 up for the gateway
    # nginx and the proxy's /proc/net/tcp6 self-lookup — while having NO global
    # IPv6 address and NO IPv6 default route. Such a pod cannot originate IPv6
    # egress at all, so there is no bypass to close. Fail-closing there took
    # down a healthy hive on an IPv4-only OpenShift cluster whose nodes also
    # lack the ip6tables `owner`/`REJECT` extensions, so the gate could not be
    # installed even though nothing could ever traverse it.
    #
    # Routability, not stack presence, is the property that decides whether an
    # IPv6 bypass is reachable — so that is what is tested. A pod that later
    # gains a global address gets the gate on its next start, and any pod that
    # HAS IPv6 egress still fails closed exactly as before.
    _ip6tables_ok=false
    _ip6_routable=false
    _ip6_stack=false
    if [ -d /proc/sys/net/ipv6 ] || [ -e /proc/net/if_inet6 ]; then
      _ip6_stack=true
    fi
    if [ "$_ip6_stack" = "true" ]; then
      # A global-scope address AND a default route are both required to send
      # IPv6 off-host. Prefer `ip`; fall back to /proc for minimal images.
      if command -v ip >/dev/null 2>&1; then
        if ip -6 addr show scope global 2>/dev/null | grep -q 'inet6' \
           && ip -6 route show default 2>/dev/null | grep -q .; then
          _ip6_routable=true
        fi
      elif [ -r /proc/net/if_inet6 ] && grep -q . /proc/net/ipv6_route 2>/dev/null; then
        # if_inet6 scope 0x00 == global; ipv6_route holds a ::/0 default when
        # the destination prefix length field (col 2) is 00.
        if awk '$4 == "00" { found=1 } END { exit !found }' /proc/net/if_inet6 2>/dev/null \
           && awk '$2 == "00" { found=1 } END { exit !found }' /proc/net/ipv6_route 2>/dev/null; then
          _ip6_routable=true
        fi
      else
        # No `ip`, and the /proc files are unreadable or ipv6_route is empty,
        # so routability cannot be determined: gVisor serves ipv6_route empty
        # while IPv6 egress works (#28117). Assume routable and let the gate
        # decide: an indeterminate probe must not be what disables enforcement.
        _ip6_routable=true
      fi
    fi
    if [ "$_ip6_stack" != "true" ]; then
      echo "[entrypoint] IPv6 stack absent from kernel — no IPv6 egress to gate"
      _ip6tables_ok=true
    elif [ "$_ip6_routable" != "true" ]; then
      echo "[entrypoint] IPv6 present but not routable (no global address and/or no default route) — no IPv6 egress to gate"
      _ip6tables_ok=true
    else
      # Same selection as IPT above; the IPv6 gate uses the filter table.
      IP6T="$(hive_select_iptables filter ip6tables-nft ip6tables ip6tables-legacy)"
      if [ -n "$IP6T" ]; then
        _ip6t_err_log="${HIVE_IP6TABLES_ERR_LOG:-/var/run/hive/hive-ip6t-err.log}"
        hive_flush_ip6tables_proxy_chain() {
          while $IP6T -D OUTPUT -j HIVE_PROXY6 2>/dev/null; do :; done
          if $IP6T -nL HIVE_PROXY6 >/dev/null 2>&1; then
            $IP6T -F HIVE_PROXY6 2>/dev/null || true
          fi
        }

        # Same jittered chain-creation retry as the IPv4 gate: one-shot
        # creation turns transient netlink/xtables contention into a
        # fail-closed crash-loop (see the 2026-08-13 note above).
        _ip6_chain_ok=false
        _ip6_try=0
        while [ "$_ip6_try" -lt 5 ]; do
          _ip6_try=$((_ip6_try + 1))
          if $IP6T -nL HIVE_PROXY6 >/dev/null 2>&1; then
            hive_flush_ip6tables_proxy_chain
            _ip6_chain_ok=true
            break
          fi
          if $IP6T -w 10 -N HIVE_PROXY6 2>"$_ip6t_err_log"; then
            _ip6_chain_ok=true
            break
          fi
          echo "[entrypoint] WARN: ip6tables chain creation attempt ${_ip6_try}/5 failed: $(hive_iptables_error_text "$_ip6t_err_log") — retrying"
          sleep $(( _ip6_try * 2 + $$ % 3 ))
        done
        # HIVE-EGRESS-RULESET-V6-BEGIN (extracted by test_entrypoint_egress_ruleset.sh)
        if [ "$_ip6_chain_ok" = "true" ]; then
          # Exemptions mirror the IPv4 chain exactly, in the same order, for
          # the same two-platform reasons (owner-UID where xt_owner exists,
          # packet mark where it does not). `|| true` on the owner lines keeps
          # their failure non-fatal on hosts without xt_owner.
          if $IP6T -A HIVE_PROXY6 -m owner --uid-owner 0 -j RETURN 2>"$_ip6t_err_log"; then
            :
          else
            echo "[entrypoint] WARN: optional ip6tables owner exemption for uid 0 failed: $(hive_iptables_error_text "$_ip6t_err_log")"
          fi
          if $IP6T -A HIVE_PROXY6 -m owner --uid-owner "$PROXY_UID" -j RETURN 2>"$_ip6t_err_log"; then
            :
          else
            echo "[entrypoint] WARN: optional ip6tables owner exemption for proxy uid ${PROXY_UID} failed: $(hive_iptables_error_text "$_ip6t_err_log")"
          fi
          _ip6_rules_ok=true
          if ! hive_run_iptables_required "ip6tables packet-mark exemption append" "$_ip6t_err_log" \
            "$IP6T" -A HIVE_PROXY6 -m mark --mark "$HIVE_PROXY_EGRESS_MARK" -j RETURN; then
            _ip6_rules_ok=false
          fi
          if [ "$_ip6_rules_ok" = "true" ] && ! hive_run_iptables_required "ip6tables IPv6 HTTPS REJECT append" "$_ip6t_err_log" \
            "$IP6T" -A HIVE_PROXY6 -p tcp --dport 443 -j REJECT --reject-with tcp-reset; then
            _ip6_rules_ok=false
          fi
          if [ "$_ip6_rules_ok" = "true" ] && ! hive_run_iptables_required "ip6tables OUTPUT hook append" "$_ip6t_err_log" \
            "$IP6T" -A OUTPUT -j HIVE_PROXY6; then
            _ip6_rules_ok=false
          fi
          if [ "$_ip6_rules_ok" = "true" ]; then
            echo "[entrypoint] ip6tables ($IP6T): outbound IPv6 :443 REJECTed (proxy has no IPv6 listener; proxy UID ${PROXY_UID} + egress mark ${HIVE_PROXY_EGRESS_MARK} exempt)"
            _ip6tables_ok=true
          else
            hive_flush_ip6tables_proxy_chain
            echo "[entrypoint] ERROR: ip6tables ruleset incomplete; flushed HIVE_PROXY6 and left IPv6 egress gate disabled"
          fi
          unset _ip6_rules_ok
        else
          echo "[entrypoint] ERROR: ip6tables chain creation failed after ${_ip6_try} attempts: $(hive_iptables_error_text "$_ip6t_err_log")"
        fi
        unset _ip6t_err_log
        # HIVE-EGRESS-RULESET-V6-END
      else
        echo "[entrypoint] ERROR: ip6tables not found — IPv6 egress cannot be gated"
      fi
    fi

    if [ "$_iptables_ok" != "true" ] || [ "$_ip6tables_ok" != "true" ]; then
      if [ "$PROXY_ADVISORY_OK" = "true" ]; then
        echo "[entrypoint] WARN: proxy egress enforcement is ADVISORY-ONLY (HIVE_PROXY_ADVISORY_OK=true set). Agents can bypass the MITM proxy — capability model is NOT enforced."
      else
        echo "[entrypoint] FATAL: could not establish forced proxy egress (IPv4 redirect established: ${_iptables_ok}; IPv6 gate established: ${_ip6tables_ok}). The ACMM capability model would be advisory-only for the failed family, allowing agents with raw tokens to bypass the MITM proxy." >&2
        echo "[entrypoint] FATAL: refusing to start. Grant NET_ADMIN + install iptables/ip6tables, or set HIVE_PROXY_ADVISORY_OK=true to deliberately run in advisory mode." >&2
        # Distinguish root cause by exit code (#3760 follow-up): netfilter
        # chain manipulation itself requires CAP_NET_ADMIN, so if the
        # bounding set lacks it, that absence is BY ITSELF sufficient to
        # explain the failure above — this IS the missing-capability case,
        # not merely "iptables had some other problem". See
        # EXIT_NET_ADMIN_REQUIRED's definition near the top of this file.
        if [ "$_cap_net_admin_in_bset" != "true" ]; then
          echo "[entrypoint] FATAL: CAP_NET_ADMIN is not in the container's capability bounding set — exiting ${EXIT_NET_ADMIN_REQUIRED} (EX_NOPERM) rather than 1." >&2
          exit "$EXIT_NET_ADMIN_REQUIRED"
        fi
        exit 1
      fi
    fi
  fi

  # Drop to non-root user for all runtime processes.
  # Claude Code refuses --dangerously-skip-permissions as root.
  #
  # ── NET_ADMIN for the proxy SO_MARK egress-gate, WITHOUT a file cap (#3760) ──
  # The hive process (proxy) needs CAP_NET_ADMIN in its EFFECTIVE set to
  # setsockopt(SO_MARK) on its own upstream dials so the forced-egress REDIRECT
  # exempts them (the ONLY exemption that works on OpenShift/OVN, where xt_owner
  # is absent — refs #2674/#2678). We used to grant this as a FILE capability on
  # /usr/local/bin/hive, but the kernel refuses execve of a file-capped binary
  # whenever the runtime's BOUNDING set lacks that cap (default docker/podman/
  # containerd, i.e. every self-hosted k3s/rootless spoke) → bare EPERM at exec,
  # the crash-loop in #3760. The binary now ships with NO file capability; we
  # instead raise NET_ADMIN as an AMBIENT capability HERE, gated on the bounding
  # set actually having it — so managed spokes (SCC/PSA grant NET_ADMIN) get the
  # cap and self-hosted spokes exec cleanly and degrade the SO_MARK path.
  #
  # $_cap_net_admin_in_bset was already computed at the top of this "if root"
  # block (before the forced-egress FATAL check above) — reused here rather
  # than re-derived, since it can't have changed and the FATAL branch's exit
  # code already depends on the two staying the same value.

  # ── System-wide git credential helper (#5343) ───────────────────────────
  # MUST happen here, in the root phase: /etc is root-owned, and the dev phase
  # below cannot write it. This is the ONLY git config any per-agent UID reads
  # — their $HOME (/data/home/agents/<name>) has no .gitconfig of its own.
  hive_write_system_gitconfig

  # ── #5369: last chance to name a handover we missed ───────────────────
  # This is the final instruction of the root phase. Every root-phase write
  # under /data has happened and the sweep has run; the next statement execs
  # as uid 1001 and can no longer chown anything. So verify HERE that the
  # paths the hive process must read are readable by the user it is about to
  # become, and if any is not, print WHICH ONE with its owner and mode.
  #
  # The config paths are included explicitly alongside the swept list because
  # they are the ones whose failure is fatal — an unreadable
  # /data/hive.yaml.runtime is #5360 verbatim, and it is the exact fault this
  # assertion exists to name in one line instead of four merges.
  # shellcheck disable=SC2086
  hive_assert_runtime_readable $HIVE_DATA_ROOT_PHASE_PATHS \
    "$HIVE_CONFIG_RUNTIME" "$HIVE_CONFIG_RUNTIME_LEGACY" /data/hive.yaml.dashboard

  # setpriv identity mirrors `gosu dev` exactly: reuid=dev (UID 1001), regid=node
  # (dev's PRIMARY login group, GID 1000 — there is NO group named `dev`), and
  # --init-groups to populate the supplementary groups from the user db for dev
  # (crucially hive-launch, so dev can still exec the 4750 su-exec helper). A
  # regid of a nonexistent `dev` group would make setpriv fail and silently drop
  # us to the gosu fallback (losing the ambient cap on managed spokes).
  _SETPRIV_ID="--reuid dev --regid node --init-groups"

  # ── The ambient set CANNOT be raised without the INHERITABLE set (#3874) ──
  # An ambient capability is only permitted to hold a bit that is in BOTH the
  # permitted and the inheritable set (kernel: cap_ambient_raise → PR_CAP_AMBIENT
  # requires the cap in pP *and* pI, capability.c). setpriv applies --ambient-caps
  # AFTER the UID change, at which point a setuid transition has already zeroed
  # pI. So `--ambient-caps +net_admin` ALONE is a silent no-op: setpriv exits 0,
  # the entrypoint prints its success line, and the process lands with
  # CapAmb=0x0 — exactly the signature seen fleet-wide (CapBnd=...a80435fb with
  # CapInh/CapPrm/CapEff/CapAmb all zero). The proxy then cannot setsockopt
  # (SO_MARK) its own upstream dial, that dial is REDIRECTed back into the proxy
  # itself, and every outbound :443 hangs until timeout while inbound is fine.
  #
  # Raising --inh-caps in the SAME setpriv call fixes it: pI keeps NET_ADMIN
  # across the credential change, so the ambient raise is legal and sticks
  # (verified live: CapInh/CapPrm/CapEff/CapAmb all become 0x1000).
  #
  # This grants net_admin and NOTHING else — no file capability, no SUID, and the
  # bounding set is still the gate above, so self-hosted spokes are unaffected.
  _SETPRIV_CAPS="--inh-caps +net_admin --ambient-caps +net_admin"

  # Probe the full invocation once (as root) so a bad flag/identity falls through
  # to the gosu fallback instead of exec-failing after the point of no return.
  #
  # The probe VERIFIES THE OUTCOME rather than trusting the exit status: it reads
  # CapAmb back out of /proc/self/status in the dropped child and requires bit 12
  # to actually be set. A setpriv that "succeeds" while producing CapAmb=0x0 (the
  # bug above, and any future kernel/util-linux regression of the same shape) is
  # therefore treated as a FAILURE and falls through to the honest gosu path,
  # instead of silently claiming an egress exemption the proxy does not have.
  _setpriv_grants_ambient_net_admin() {
    # shellcheck disable=SC2086
    _probe_amb="$(setpriv $_SETPRIV_CAPS $_SETPRIV_ID \
      sh -c 'grep -m1 "^CapAmb:" /proc/self/status' 2>/dev/null | awk '{print $2}')"
    [ -n "$_probe_amb" ] && [ $(( 0x${_probe_amb} & 0x1000 )) -ne 0 ]
  }

  if [ "$_cap_net_admin_in_bset" = "true" ] \
     && command -v setpriv >/dev/null 2>&1 \
     && _setpriv_grants_ambient_net_admin; then
    # Managed spoke: bounding set HAS NET_ADMIN and setpriv can raise it into the
    # ambient set. Drop to dev WITH ambient+effective NET_ADMIN so the Go hive
    # process can SO_MARK its proxy dials.
    echo "[entrypoint] Dropping to dev user (ambient CAP_NET_ADMIN granted for proxy SO_MARK egress-gate)"
    # shellcheck disable=SC2086
    exec setpriv $_SETPRIV_CAPS $_SETPRIV_ID "$0" "$@"
  elif command -v gosu >/dev/null 2>&1 && gosu dev true 2>/dev/null; then
    if [ "$_cap_net_admin_in_bset" != "true" ]; then
      # Self-hosted / rootless spoke: no NET_ADMIN in the bounding set. Do NOT
      # attempt the ambient raise (setpriv would error). The binary execs fine
      # (no file cap), but the proxy's SO_MARK egress exemption is unavailable.
      # The only remaining self-exemption is the owner-UID RETURN appended above
      # — and that one is CONDITIONAL: it is appended with `|| true` and silently
      # does not exist on kernels without the xt_owner module (OpenShift/OVN and
      # some IKS/OKE node images: "Extension owner revision 0 not supported").
      # So do NOT promise it here. Report what is actually in the chain, which is
      # verifiable, instead of asserting a backstop that may not be loaded.
      # The Go proxy logs the unmarked dial once
      # (src/crux/proxy/github_proxy.go warnSockMarkOnce).
      if "${IPT:-iptables}" -t nat -C HIVE_PROXY -m owner --uid-owner "$PROXY_UID" -j RETURN 2>/dev/null; then
        _owner_backstop="present (xt_owner loaded) — proxy dials still exempt via owner-UID"
      else
        _owner_backstop="ABSENT (no xt_owner on this kernel) — the proxy has NO self-exemption; outbound :443 from the proxy will loop back into the redirect"
      fi
      echo "[entrypoint] NOTICE: CAP_NET_ADMIN is not in the bounding set — the forced-proxy egress exemption (SO_MARK) is unavailable. Owner-UID backstop: ${_owner_backstop}. Grant NET_ADMIN (securityContext capabilities.add / --cap-add NET_ADMIN) for full egress attribution."
    else
      # Bounding set HAD NET_ADMIN but setpriv was missing, or the probe proved
      # the ambient bit did NOT survive the drop (the #3874 silent no-op). Fall
      # back to gosu with an honest warning: this path has no SO_MARK exemption.
      echo "[entrypoint] WARN: setpriv unavailable, or the ambient CAP_NET_ADMIN raise did not survive the privilege drop (verified CapAmb bit 12 unset), despite NET_ADMIN in the bounding set — falling back to gosu (SO_MARK egress exemption unavailable)."
    fi
    echo "[entrypoint] Dropping to dev user"
    exec gosu dev "$0" "$@"
  else
    echo "[entrypoint] WARN: gosu unavailable or failed, continuing as root"
  fi
fi

# ── Non-root setup and process launch (runs as dev) ────────────────────

# Ensure vault directories exist
mkdir -p /data/vaults
if [ -n "${HIVE_WIKI_GIT_URL:-}" ] && [ ! -d /data/vaults/hive-wiki/.git ]; then
  echo "[entrypoint] Cloning wiki vault from ${HIVE_WIKI_GIT_URL}..."
  git clone "${HIVE_WIKI_GIT_URL}" /data/vaults/hive-wiki 2>/dev/null || \
    echo "[entrypoint] Git clone failed — vault will be initialized empty"
fi
mkdir -p /data/vaults/hive-wiki

# Configure git identity and credential helper for GitHub App token.
#
# TWO LAYERS, DELIBERATELY (#5343):
#
#  1. /etc/gitconfig (SYSTEM) — written in the root phase above by
#     hive_write_system_gitconfig. This is the layer that matters for AGENTS:
#     every per-agent UID runs with its own $HOME (/data/home/agents/<name>)
#     which has no .gitconfig, so the system file is the ONLY config they read.
#
#  2. ~dev/.gitconfig (GLOBAL, this block) — the dev user's own config, which
#     the contributor-relay / local-mode / `just contribute-*` paths and any
#     interactive `docker exec` shell have always used. Kept because those
#     paths are not agent-UID paths, and because a hive that could not become
#     root (the "continuing as root" / already-non-root boot) never reaches
#     layer 1 at all — this block is then the only wiring there is.
#
# These do not fight: git precedence is system < global < local, and both
# layers set the SAME helper for the SAME hosts, so the global layer shadows
# nothing. What went wrong before was having ONLY layer 2.
_hgc_identity="$(hive_git_bot_identity)"
git config --global user.name "${_hgc_identity%%	*}"
git config --global user.email "${_hgc_identity#*	}"
git config --global --replace-all credential.helper ""
git config --global --replace-all "credential.https://github.com.helper" "/usr/local/bin/git-credential-hive.sh"

# Also wire the credential helper for this hive's ACTUAL GitHub host when it
# is NOT public github.com (a GitHub Enterprise instance, e.g. github.ibm.com).
#
# Without this, a hive whose repos/App live on GHE only ever gets the helper
# registered for credential.https://github.com.helper (above). git matches
# credential helpers by exact host, so `git clone https://github.ibm.com/...`
# never invokes ANY helper for that host, falls through to an interactive
# prompt, and fails in this non-interactive shell with "fatal: could not read
# Username for 'https://github.ibm.com': terminal prompts disabled" — this was
# reported live from a GHE hive (devx-prod/epx-vscode-ext-poc) where scanner
# and quality (which talk to the GitHub API, not git-over-HTTPS) worked fine
# while guide's `git clone` could not authenticate at all.
#
# The host derivation lives in hive_ghe_git_host() at the top of this file so
# the system and global layers cannot drift apart.
GHE_GIT_HOST="$(hive_ghe_git_host)"
if [ -n "$GHE_GIT_HOST" ]; then
  git config --global --replace-all "credential.https://${GHE_GIT_HOST}.helper" "/usr/local/bin/git-credential-hive.sh"
  echo "[entrypoint] git credential helper wired for GitHub Enterprise host: ${GHE_GIT_HOST}"
fi

# ── Startup assertion: is the helper actually reachable from an AGENT UID? ──
#
# The whole point of #5343 is that the wiring LOOKED right (it was present in
# ~dev/.gitconfig) while being invisible to every agent. So assert the property
# that actually matters — "a process whose $HOME is not /home/dev resolves the
# helper" — rather than "we ran git config successfully".
#
# HOME=/nonexistent is the cheapest faithful stand-in for an agent UID here:
# it removes the global layer exactly the way an agent's own empty $HOME does,
# leaving only the system layer under test. GIT_CONFIG_NOSYSTEM is explicitly
# NOT set — the system layer is the thing being verified.
_cred_probe_host="${GHE_GIT_HOST:-github.com}"
_cred_probe="$(HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent \
  git config --get-regexp "^credential\." 2>/dev/null | grep -c "git-credential-hive.sh" || true)"
if [ "${_cred_probe:-0}" -gt 0 ]; then
  echo "[entrypoint] git credential helper VERIFIED reachable without a per-user .gitconfig (system layer, ${_cred_probe} host entries; agent UIDs will resolve it for ${_cred_probe_host})"
else
  echo "[entrypoint] WARN: git credential helper is NOT reachable from a process without a per-user .gitconfig. Every per-agent UID will commit branches it cannot push, and hive-open-pr will report the branch as missing from the remote. Check that /etc/gitconfig exists and is mode 0644. See hivecommons/hive#5343."
fi

# Generate initial GitHub App token if credentials are available
if [ -x /usr/local/bin/hive-config.sh ]; then
  # shellcheck disable=SC1091
  . /usr/local/bin/hive-config.sh 2>/dev/null || true
fi
# Use the dev-readable copy if the configured key file isn't readable
if [ -n "${GH_APP_KEY_FILE:-}" ] && [ ! -r "$GH_APP_KEY_FILE" ]; then
  if [ -r /var/run/hive-metrics/gh-app-key.pem ]; then
    export GH_APP_KEY_FILE=/var/run/hive-metrics/gh-app-key.pem
  fi
fi
if [ -n "${GH_APP_ID:-}" ] && [ -n "${GH_APP_INSTALLATION_ID:-}" ]; then
  echo "[entrypoint] Generating GitHub App token..."
  /usr/local/bin/gh-app-token.sh >/dev/null 2>&1 && \
    echo "[entrypoint] Token cached at /var/run/hive-metrics/gh-app-token.cache" || \
    echo "[entrypoint] WARN: GitHub App token generation failed"
  HIVE_GITHUB_TOKEN="$(cat /var/run/hive-metrics/gh-app-token.cache 2>/dev/null || true)"
  export HIVE_GITHUB_TOKEN
fi

# Load Copilot PAT from persistent volume so the Go binary can inject it
# into agent tmux sessions via COPILOT_GITHUB_TOKEN env var.
COPILOT_PAT_FILE="/data/copilot-token-pat"
if [ -f "$COPILOT_PAT_FILE" ] && [ -s "$COPILOT_PAT_FILE" ]; then
  export COPILOT_GITHUB_TOKEN
  COPILOT_GITHUB_TOKEN="$(cat "$COPILOT_PAT_FILE")"
  echo "[entrypoint] Copilot PAT loaded from $COPILOT_PAT_FILE"
fi

# ── Proxy CA trust for the MAIN Go hive process (race-free) ──────────────
#
# CHICKEN-AND-EGG (fixed in the Go binary; this block is now belt-and-suspenders):
# /data/proxy-ca.pem is GENERATED BY the Go proxy at runtime
# (proxy.NewGitHubProxy → loadOrGenerateCA). On a fresh-PVC boot it does NOT
# exist when the entrypoint reaches the `[ -f /data/proxy-ca.pem ]` gate below,
# so SSL_CERT_FILE was never exported and the Go process launched trusting only
# the (still-installing) system store → a multi-minute post-roll window where
# every token mint failed "x509: certificate signed by unknown authority".
# The Go binary now establishes its OWN proxy-CA trust: the token-mint HTTP
# client (pkg/github/proxytrust.go) carries a RootCAs pool = system roots +
# /data/proxy-ca.pem, LAZILY reloaded from disk, so the first mint after the
# proxy writes the CA trusts it immediately, with no dependency on this export.
# The block below is kept because it still helps Node/sub-processes and any Go
# restart, and it is now correct whether or not the CA exists yet at this point.
#
# The Go hive process makes GitHub App token calls
# (POST /app/installations/{id}/access_tokens). With F5 forced egress enabled
# (the iptables REDIRECT of all outbound :443 to the MITM proxy, set up above),
# those calls hit the proxy, which presents a cert forged by /data/proxy-ca.pem.
# Go's crypto/x509 must trust that CA or every token mint fails with
# "x509: certificate signed by unknown authority" → "all N repos failed" → the
# agent loop is dead (verified live on the console hive).
#
# We CANNOT rely on the system-trust install below (the gosu/update-ca-certificates
# block after the launch) for the Go process, for two reasons:
#   1. RACE: the Go process starts here, BEFORE that install runs, and Go caches
#      the system cert pool at first TLS handshake. A boot-time gosu failure
#      ("WARN: proxy CA install via gosu failed", seen live) then leaves the
#      already-running Go process permanently unable to verify the proxy cert —
#      the later CA-watch re-install loop cannot fix a pool Go already cached.
#   2. Go honors SSL_CERT_FILE at handshake time (NOT cached like the system
#      bundle), so pointing it at a file we control is robust and race-free.
#
# We point SSL_CERT_FILE at a COMBINED bundle = public roots + proxy CA, NOT the
# proxy CA alone. Rationale: SSL_CERT_FILE REPLACES the trust set, so proxy-CA-only
# would make Go trust ONLY the proxy CA and break any HTTPS that does NOT traverse
# the MITM proxy — which happens in advisory mode (HIVE_PROXY_ADVISORY_OK=true, no
# iptables redirect: the Go process then reaches api.github.com / a GHE host
# directly with a REAL public cert). The combined bundle trusts BOTH the real
# public roots AND the proxy CA, so it is correct whether or not egress is forced.
SSL_CERT_BUNDLE="/data/proxy-ca-bundle.pem"
SYSTEM_CA_BUNDLE="/etc/ssl/certs/ca-certificates.crt"
if [ -f /data/proxy-ca.pem ] && [ -f "$SYSTEM_CA_BUNDLE" ]; then
  if cat "$SYSTEM_CA_BUNDLE" /data/proxy-ca.pem > "$SSL_CERT_BUNDLE" 2>/dev/null; then
    export SSL_CERT_FILE="$SSL_CERT_BUNDLE"
    echo "[entrypoint] SSL_CERT_FILE=$SSL_CERT_BUNDLE (public roots + proxy CA) for Go hive process"
  else
    echo "[entrypoint] WARN: could not build combined CA bundle $SSL_CERT_BUNDLE; Go hive will rely on system trust store (racy)"
  fi
elif [ -f /data/proxy-ca.pem ]; then
  # No system bundle on disk (unusual): fall back to proxy CA alone so at least
  # proxied HTTPS verifies. Direct (non-proxied) HTTPS would fail here, but with
  # forced egress every :443 is proxied anyway.
  export SSL_CERT_FILE="/data/proxy-ca.pem"
  echo "[entrypoint] WARN: no system CA bundle at $SYSTEM_CA_BUNDLE; SSL_CERT_FILE=/data/proxy-ca.pem (proxy CA only)"
fi

# ── Config-path argv reconciliation (#4973) ───────────────────────────
# Both config branches above have a read-only escape hatch: when the config
# path cannot be written they `export HIVE_CONFIG=<runtime config>` and log
# "config path is read-only — using ... directly". That export was INERT.
#
# main.go reads HIVE_CONFIG only to pick the DEFAULT of its -config flag:
#
#   defaultConfig := "/etc/hive/hive.yaml"
#   if envCfg := os.Getenv("HIVE_CONFIG"); envCfg != "" { defaultConfig = envCfg }
#   configPath := flag.String("config", defaultConfig, ...)
#
# and the image's own CMD passes the flag EXPLICITLY
# (Dockerfile: CMD ["--config", "/etc/hive/hive.yaml"]), which outranks any
# default. So on every hive whose config path is read-only — a bind-mounted
# hive.yaml under docker/podman is the common case — the binary loaded the
# stale read-only file while the entrypoint believed it had redirected it.
#
# The damage is not confined to that boot. Config.Save() writes
# /data/hive.yaml.runtime unconditionally, so the first save of any kind
# (dashboard edit, heartbeat-delivered config) wrote the STALE config back
# over the runtime file that held the operator's real state. Observed as an
# ACMM level set from the dashboard reverting on the next restart, twice, with
# /data fully intact (#4973).
#
# main.go cannot fix this on its own: an explicit --config coming from the
# image's CMD is indistinguishable from one an operator typed. The entrypoint
# is the component that knows the config path is stale, so it has to say so in
# the argv it actually launches with.
#
# APPENDED, not substituted: Go's flag package processes occurrences in order
# and keeps the last, so `--config <stale> ... --config $HIVE_CONFIG` resolves
# to HIVE_CONFIG without this script having to parse and rewrite the CMD.
#
# When HIVE_CONFIG is unset (the ordinary case, where the cp above succeeded
# and the config path IS current) nothing is appended and the CMD applies
# unchanged. When an operator sets HIVE_CONFIG themselves, this makes the
# binary honour it — which is what the variable already means everywhere else
# in this script (HIVE_CONFIG_PATH is derived from it at the top).
if [ -n "${HIVE_CONFIG:-}" ]; then
  set -- "$@" --config "$HIVE_CONFIG"
  echo "[entrypoint] Config path pinned for the Go binary: --config $HIVE_CONFIG"
fi

# Auto-provision a per-instance terminal signing key on standalone spokes
# (#6489). `Open a terminal` used to 503 forever on a docker-compose spoke that
# is not hub-provisioned: hub.TerminalSigningKey() (now
# terminalassert.SigningKey()) needs either HIVE_TERMINAL_KEY (hub-injected) or
# HIVE_HUB_SECRET+HIVE_ID (self-derive), and a standalone spoke has neither, by
# design — audit N3 deliberately left no fleet-uniform or public-value fallback
# in that resolver.
#
# The Go dashboard now has its OWN persisted-random-file fallback lane for this
# exact case (pkg/terminalassert's fallbackSigningKey, same pattern as
# pkg/dashboard's invite-key fallback), but it is lazy — it only runs the first
# time a terminal is actually requested — and the Node proxy
# (proxy/server.js) resolves TERMINAL_SIGNING_KEY from its environment ONCE, at
# module load, before it can ever see a file the Go side has not written yet.
# So this step does the SAME resolution/generation eagerly, right here, before
# EITHER process starts, and exports the result as HIVE_TERMINAL_KEY so both
# the Go minter and the Node verifier converge on lane 1 (the hub-injected env
# var) with an IDENTICAL value from their very first request — never a race
# between whichever process happens to run first.
#
# Deliberately skipped when this hive IS hub-provisioned (either lane already
# resolves): HIVE_TERMINAL_KEY set, or HIVE_HUB_SECRET+HIVE_ID both set, mean
# the Go and Node per-hive derivations already agree with no file needed, and a
# hub-provisioned hive must keep using its per-hive key, never a local
# standalone-only fallback.
hive_ensure_terminal_signing_key() {
  if [ -n "${HIVE_TERMINAL_KEY:-}" ]; then
    return 0
  fi
  if [ -n "${HIVE_HUB_SECRET:-}" ] && [ -n "${HIVE_ID:-}" ]; then
    return 0
  fi

  TERMKEY_DIR="${HIVE_TERMINAL_KEY_DIR:-/data/.hive}"
  TERMKEY_FILE="$TERMKEY_DIR/terminal-key"

  mkdir -p "$TERMKEY_DIR" 2>/dev/null || true
  chmod 700 "$TERMKEY_DIR" 2>/dev/null || true

  if [ ! -s "$TERMKEY_FILE" ]; then
    # 32 bytes of /dev/urandom rendered as lowercase hex — same shape as the Go
    # side's crypto/rand fallback (hex.EncodeToString), and no dependency on
    # openssl, which the runtime image does not ship.
    (
      umask 077
      head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TERMKEY_FILE.tmp" \
        && mv -f "$TERMKEY_FILE.tmp" "$TERMKEY_FILE"
    ) 2>/dev/null || true
    chmod 600 "$TERMKEY_FILE" 2>/dev/null || true
  fi

  if [ -s "$TERMKEY_FILE" ]; then
    HIVE_TERMINAL_KEY="$(cat "$TERMKEY_FILE" 2>/dev/null)"
    if [ -n "$HIVE_TERMINAL_KEY" ]; then
      export HIVE_TERMINAL_KEY
      echo "[entrypoint] auto-provisioned a per-instance terminal signing key for this standalone spoke (#6489); set HIVE_TERMINAL_KEY to override"
    fi
  else
    echo "[entrypoint] WARN: could not generate/persist a fallback terminal signing key at $TERMKEY_FILE; \"Open a terminal\" may 503 until HIVE_TERMINAL_KEY is set or the Go dashboard's own lazy fallback runs"
  fi
}
hive_ensure_terminal_signing_key

# Per-boot attach key for user-session terminals. ttyd listens on loopback and
# its credential (when any) is on its command line, which a session uid can
# read in /proc, so session attaches are gated instead by a per-session token
# HMAC'd with this key: the dashboard proxy computes it (HIVE_TTYD_ATTACH_KEY in
# the hive's env), ttyd-tmux.sh verifies it (same env, inherited by ttyd). The
# key lives only in those two processes' environments, which other uids cannot
# read, and is never passed to a session. Without it every session attach fails
# closed. An operator-supplied value wins.
hive_ensure_ttyd_attach_key() {
  if [ -z "${HIVE_TTYD_ATTACH_KEY:-}" ]; then
    HIVE_TTYD_ATTACH_KEY="$(head -c 32 /dev/urandom 2>/dev/null | od -An -tx1 | tr -d ' \n')"
  fi
  if [ -n "$HIVE_TTYD_ATTACH_KEY" ]; then
    export HIVE_TTYD_ATTACH_KEY
  else
    echo "[entrypoint] WARN: could not generate HIVE_TTYD_ATTACH_KEY; user-session terminals will refuse to attach"
  fi
}
hive_ensure_ttyd_attach_key



# ── ttyd transport decision (GHSA-4gvf-ww8h-xwq9) ──────────────────────
# SECURITY: ttyd is a WRITABLE terminal into the container that holds the
# GitHub credentials, so the only path to it is the Node proxy's /terminal
# route (and the Go dashboard's own /terminal proxy), which authenticate
# first (cookie on hosted hives, ?token= on self-hosted). By DEFAULT ttyd
# listens on a Unix socket in a 0700 directory only the hive's own uid can
# traverse, so no other uid in the container can reach it at all and no
# credential is needed (ttyd's -c credential used to be the dashboard token,
# world-readable in /proc/<ttyd-pid>/cmdline). An operator who sets
# HIVE_TTYD_BIND keeps the legacy TCP mode, credentialed exactly as before.
# The DECISION is made and exported here, before the Go binary and the Node
# proxy start, so all three processes pick the same transport; the ttyd
# launch itself (credential, listen args, respawn loop) happens at the
# bottom of this script, after the servers are up.
TTYD_BIND="${HIVE_TTYD_BIND:-}"
TTYD_SOCKET="${HIVE_TTYD_SOCKET:-/var/run/hive/ttyd.sock}"
TTYD_TRANSPORT="tcp"
TTYD_LISTEN_ARGS=""
if [ -z "$TTYD_BIND" ]; then
  TTYD_SOCK_DIR="$(dirname "$TTYD_SOCKET")"
  # 0700 owner-only is the control: the socket grants a writable terminal,
  # and group node IS the agents, so neither group nor other may traverse.
  # Both stat dialects so the check also behaves on the shells the tests
  # run under. Anything not provably 0700-and-writable falls back to TCP.
  mkdir -p "$TTYD_SOCK_DIR" 2>/dev/null && chmod 700 "$TTYD_SOCK_DIR" 2>/dev/null || true
  TTYD_SOCK_MODE="$(stat -c %a "$TTYD_SOCK_DIR" 2>/dev/null || stat -f %Lp "$TTYD_SOCK_DIR" 2>/dev/null || echo 000)"
  if [ -d "$TTYD_SOCK_DIR" ] && [ -w "$TTYD_SOCK_DIR" ] && [ "$TTYD_SOCK_MODE" = "700" ]; then
    TTYD_TRANSPORT="socket"
    TTYD_LISTEN_ARGS="-i ${TTYD_SOCKET}"
  else
    echo "[entrypoint] WARN: cannot use ttyd socket ${TTYD_SOCKET} (dir missing, unwritable or not 0700); falling back to loopback TCP with the ttyd credential"
  fi
fi
# The LOCAL name is TTYD_TRANSPORT; the name the Go dashboard and the Node
# proxy read is HIVE_TTYD_TRANSPORT. #23978 ended this block with a bare
# `export HIVE_TTYD_TRANSPORT` — the right name, never assigned — so an EMPTY
# value was exported: the Go proxy read "" and, correctly, fell back to TCP
# :7681 while ttyd was listening on the Unix socket, and every /terminal/
# request answered 502 "Terminal unavailable". Assign the local INTO the
# exported name, on BOTH branches (socket AND the TCP fallback), so all three
# processes always agree. src/deploy/test_ttyd_transport_export.sh asserts on
# the environment a child process actually inherits.
export HIVE_TTYD_TRANSPORT="${TTYD_TRANSPORT}"

echo "[entrypoint] Starting Go binary on :${HIVE_API_PORT} (uid=$(id -u))"
hive "$@" &
HIVE_PID=$!

sleep 1

# Install the MITM proxy CA into the system trust store so that
# agent sub-processes (git, curl) trust the forged certificates.
# Also set NODE_EXTRA_CA_CERTS for Node.js (Copilot, etc.).
#
# NOTE: this system-bundle install is NO LONGER the trust path for the Go hive
# process — that now uses SSL_CERT_FILE (the combined bundle built before the
# launch above), which is race-free and survives a gosu failure here. So unlike
# the F5 egress enforcement (fatal on failure), a failure of THIS install is
# recoverable and must NOT be fatal: it only affects sub-processes that read the
# system store, and even those have the combined-bundle fallback via .bashrc /
# NODE_EXTRA_CA_CERTS. We log clearly but continue.
if [ -f /data/proxy-ca.pem ]; then
  if command -v gosu >/dev/null 2>&1; then
    gosu root sh -c 'cp /data/proxy-ca.pem /usr/local/share/ca-certificates/hive-proxy-ca.crt && update-ca-certificates' 2>/dev/null \
      && echo "[entrypoint] proxy CA installed to system trust store" \
      || echo "[entrypoint] WARN: proxy CA install via gosu failed (recoverable: Go hive uses SSL_CERT_FILE combined bundle; sub-processes use NODE_EXTRA_CA_CERTS / .bashrc SSL_CERT_FILE)"
  elif cp /data/proxy-ca.pem /usr/local/share/ca-certificates/hive-proxy-ca.crt 2>/dev/null; then
    update-ca-certificates 2>/dev/null && echo "[entrypoint] proxy CA installed to system trust store"
  else
    echo "[entrypoint] WARN: could not install proxy CA to system store (non-root; recoverable via SSL_CERT_FILE / NODE_EXTRA_CA_CERTS)"
  fi
  # Prefer the combined bundle (public roots + proxy CA) for Node.js too, for the
  # same advisory-mode safety as the Go process; fall back to the proxy CA alone.
  if [ -f /data/proxy-ca-bundle.pem ]; then
    export NODE_EXTRA_CA_CERTS=/data/proxy-ca-bundle.pem
  else
    export NODE_EXTRA_CA_CERTS=/data/proxy-ca.pem
  fi
  echo "[entrypoint] NODE_EXTRA_CA_CERTS=$NODE_EXTRA_CA_CERTS set for Node.js agents"
fi
# Watch for CA cert changes (Go binary may regenerate it) and re-install into
# the system store AND rebuild the combined SSL_CERT_FILE bundle so sub-processes
# and any future Go restart pick up the new proxy CA. (A restart is required for
# the already-running Go process to re-read SSL_CERT_FILE — Go caches it — but the
# supervisor restarts the process, which then reads the freshly-rebuilt bundle.)
(
  PREV_HASH=""
  while true; do
    sleep 10
    [ -f /data/proxy-ca.pem ] || continue
    CUR_HASH=$(sha256sum /data/proxy-ca.pem 2>/dev/null | cut -d' ' -f1)
    if [ -n "$CUR_HASH" ] && [ "$CUR_HASH" != "$PREV_HASH" ]; then
      cp /data/proxy-ca.pem /usr/local/share/ca-certificates/hive-proxy-ca.crt 2>/dev/null \
        && update-ca-certificates 2>/dev/null \
        && echo "[entrypoint] proxy CA re-installed to system trust store (hash changed)"
      if [ -f "$SYSTEM_CA_BUNDLE" ]; then
        cat "$SYSTEM_CA_BUNDLE" /data/proxy-ca.pem > "$SSL_CERT_BUNDLE" 2>/dev/null \
          && echo "[entrypoint] combined CA bundle rebuilt at $SSL_CERT_BUNDLE (proxy CA hash changed)"
      fi
      PREV_HASH="$CUR_HASH"
    fi
  done
) &

echo "[entrypoint] Starting Node.js proxy on :${HIVE_PROXY_PORT} → :${HIVE_API_PORT}"
cd /opt/hive/proxy && node server.js &
PROXY_PID=$!

TTYD_PORT="${HIVE_TTYD_PORT:-7681}"
# The ttyd launch. The transport was decided and exported above (before the
# Go binary and the proxy started); this half only renders the flags.
TTYD_CRED=""
if [ "$TTYD_TRANSPORT" = "tcp" ]; then
  TTYD_CRED="${HIVE_TTYD_CREDENTIAL:-}"
  if [ -z "$TTYD_CRED" ] && [ -n "${HIVE_DASHBOARD_TOKEN:-}" ]; then
    TTYD_CRED="hive:${HIVE_DASHBOARD_TOKEN}"
  fi
fi
if [ -n "${HIVE_TTYD_CREDENTIAL:-}" ] && [ "$TTYD_TRANSPORT" = "socket" ]; then
  echo "[entrypoint] NOTE: HIVE_TTYD_CREDENTIAL is ignored in socket mode — the socket's 0700 directory is the gate, and a -c credential would put its value on ttyd's world-readable argv (GHSA-4gvf-ww8h-xwq9). Set HIVE_TTYD_BIND to run TCP mode with a credential."
fi
# CRED_ARGS carries ONLY the credential. --url-arg (-a) is passed unconditionally
# on the ttyd command line below and must never live in here: #4593 was caused by
# this branch REPLACING a CRED_ARGS that was also carrying -a, which silently
# dropped --url-arg on every hive with a dashboard token (i.e. effectively all of
# them — bin/hive-podman-setup.sh generates HIVE_DASHBOARD_TOKEN unconditionally
# and the Compose stack requires it). Keep the two concerns in separate places so
# the next edit to the credential branch cannot take --url-arg down with it.
CRED_ARGS=""
if [ -n "$TTYD_CRED" ]; then
  CRED_ARGS="-c ${TTYD_CRED}"
fi
# The listen arguments: a socket path in socket mode, bind address and port
# in TCP mode (the loopback bind is the TCP-mode control from #2178; the
# socket's 0700 directory replaces it in socket mode).
TTYD_ADDR_ARGS="${TTYD_LISTEN_ARGS}"
if [ "$TTYD_TRANSPORT" != "socket" ]; then
  [ -z "$TTYD_BIND" ] && TTYD_BIND="127.0.0.1"
  TTYD_ADDR_ARGS="-i ${TTYD_BIND} -p ${TTYD_PORT}"
fi
# The socket path is not a secret: it grants nothing without traverse on the
# 0700 directory that holds it.
TTYD_DESC="unix socket ${TTYD_SOCKET}"
if [ "$TTYD_TRANSPORT" != "socket" ]; then
  TTYD_DESC="${TTYD_BIND}:${TTYD_PORT}"
fi
echo "[entrypoint] Starting ttyd on ${TTYD_DESC}"
# Wrap ttyd in a respawn loop: ttyd exits on SIGHUP (its close signal),
# and orphaned LISTEN sockets block rebind, so we wait before retrying.
#
# The loop must survive a HUP but must NOT ignore it: an ignored signal is
# inherited across exec, so `trap '' HUP` here made ttyd AND every
# ttyd-tmux.sh it spawned ignore SIGHUP (visible as SigIgn on their
# /proc status). SIGHUP is exactly the signal ttyd sends its child when the
# browser closes the terminal, and a non-interactive bash can neither trap nor
# reset a signal it inherited ignored, so no attach ever ended and tmux clients
# piled up on every session ("26 attached"). A handler that does nothing
# (`trap ':' HUP`) keeps the loop alive the same way, but a caught signal
# resets to its default disposition on exec, so ttyd's children see SIGHUP.
TTYD_RESPAWN_DELAY_SECS=5
(
  trap ':' HUP
  while true; do
    # -a/--url-arg lets ttyd forward the ?arg=<session> that the dashboard puts in
    # every terminal link (src/pkg/dashboard/static/index.html) through to
    # ttyd-tmux.sh. Without it ttyd discards the query, the attach script falls
    # back to its default session name, and the browser terminal dies with
    # "no tmux socket found for session 'supervisor'" (#4593).
    # shellcheck disable=SC2086
    ttyd -W -a ${CRED_ARGS} ${TTYD_ADDR_ARGS} -t fontSize=14 -t disableLeaveAlert=true /usr/local/bin/ttyd-tmux.sh
    echo "[entrypoint] ttyd exited (rc=$?), respawning in ${TTYD_RESPAWN_DELAY_SECS}s..."
    sleep "$TTYD_RESPAWN_DELAY_SECS}"
  done
) &
TTYD_PID=$!

cleanup() {
  echo "[entrypoint] Shutting down..."
  # PVC backup is managed by Save() — no shutdown backup needed
  kill "$TTYD_PID" 2>/dev/null || true
  kill "$PROXY_PID" 2>/dev/null || true
  kill "$HIVE_PID" 2>/dev/null || true
  wait "$HIVE_PID" 2>/dev/null || true
  wait "$PROXY_PID" 2>/dev/null || true
}
trap cleanup INT TERM

wait "$HIVE_PID"
