#!/usr/bin/env python3
"""Daily CephFS usage report (hivecommons/hive#20927).

Read-only by default. It answers "who holds the shared CephFS pool":

  * per-namespace CephFS usage, by mapping each subvolume's bytes_used to the
    PersistentVolume that names it (spec.csi.volumeAttributes.subvolumeName)
    and that PV's claimRef namespace;
  * orphan subvolumes: subvolumes no PV refers to;
  * OSD and pool fill.

It writes the summary and the full JSON to a ConfigMap in its own namespace,
logs the summary, and posts it to ntfy when NTFY_SERVER and NTFY_TOPIC are set
(the same ntfy path the hub uses for operator alerts).

It never deletes another team's data. The one write it can do is remove an
orphan subvolume that holds 0 bytes and is older than ORPHAN_MIN_AGE_DAYS, and
only when DELETE_EMPTY_ORPHANS=true (default false).

Only the Python standard library is used, so it runs in the rook-ceph-tools
image, which ships the ceph CLI and python3 but not kubectl.
"""

import datetime as dt
import json
import os
import ssl
import subprocess
import sys
import urllib.error
import urllib.request

# Knobs. Every value has an env override; see README.md.
CEPH_FS = os.environ.get("CEPH_FS", "")  # empty: every filesystem
CEPH_ARGS = os.environ.get("CEPH_ARGS_EXTRA", "").split()
CEPH_TIMEOUT_S = int(os.environ.get("CEPH_TIMEOUT_SECONDS", "120"))
TOP_N = int(os.environ.get("TOP_NAMESPACES", "15"))
DELETE_EMPTY_ORPHANS = os.environ.get("DELETE_EMPTY_ORPHANS", "false").lower() == "true"
# An orphan must be at least this old before it may be deleted; a lower env
# value is raised to it. CSI creates the subvolume before the PV, so a young
# empty orphan may be a volume still being provisioned.
ORPHAN_MIN_AGE_FLOOR_DAYS = 7
ORPHAN_MIN_AGE_DAYS = max(ORPHAN_MIN_AGE_FLOOR_DAYS, int(os.environ.get("ORPHAN_MIN_AGE_DAYS", "7")))
OSD_WARN_PERCENT = float(os.environ.get("OSD_WARN_PERCENT", "75"))
REPORT_NAMESPACE = os.environ.get("REPORT_NAMESPACE", "")
REPORT_CONFIGMAP = os.environ.get("REPORT_CONFIGMAP", "ceph-usage-report")
NTFY_SERVER = os.environ.get("NTFY_SERVER", "").rstrip("/")
NTFY_TOPIC = os.environ.get("NTFY_TOPIC", "")
NTFY_TIMEOUT_S = int(os.environ.get("NTFY_TIMEOUT_SECONDS", "15"))
CSI_DRIVER_SUFFIX = os.environ.get("CEPHFS_CSI_DRIVER_SUFFIX", "cephfs.csi.ceph.com")

SA_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"
GIB = 1024 ** 3
UNMAPPED = "(no PV)"


# ---------------------------------------------------------------------------
# Pure logic (unit-tested in test_report.py)
# ---------------------------------------------------------------------------

def pv_subvolume_index(pvs):
    """Map subvolume name -> {pv, namespace, claim, phase} for CephFS CSI PVs.

    pvs is the "items" list of a PersistentVolumeList. A PV that is not a
    CephFS CSI volume, or does not name a subvolume, is ignored. A Released PV
    keeps its claimRef, so its bytes still count against the namespace that
    owned it, flagged by phase.
    """
    index = {}
    for pv in pvs or []:
        spec = pv.get("spec") or {}
        csi = spec.get("csi") or {}
        if not str(csi.get("driver", "")).endswith(CSI_DRIVER_SUFFIX):
            continue
        attrs = csi.get("volumeAttributes") or {}
        # Dynamic volumes name their subvolume. A static PV only carries a
        # rootPath (/volumes/<group>/<subvolume>/<uuid>); every path segment
        # is indexed so that subvolume is never mistaken for an orphan.
        names = [attrs.get("subvolumeName") or ""]
        names += [seg for seg in str(attrs.get("rootPath") or "").split("/") if seg]
        names = [n for n in names if n]
        if not names:
            continue
        claim = spec.get("claimRef") or {}
        ref = {
            "pv": (pv.get("metadata") or {}).get("name", ""),
            "namespace": claim.get("namespace", ""),
            "claim": claim.get("name", ""),
            "phase": (pv.get("status") or {}).get("phase", ""),
            "reclaim_policy": spec.get("persistentVolumeReclaimPolicy", ""),
        }
        for name in names:
            index.setdefault(name, ref)
    return index


def map_usage(subvolumes, index):
    """Attribute each subvolume's bytes to a namespace.

    subvolumes is a list of {fs, group, name, bytes_used, created_at}.
    Returns (per_namespace, orphans) where per_namespace maps namespace ->
    {bytes, subvolumes, released_bytes} and orphans lists subvolumes with no
    PV, largest first.
    """
    per_ns = {}
    orphans = []
    for sv in subvolumes:
        ref = index.get(sv["name"])
        if ref is None:
            orphans.append(sv)
            continue
        ns = ref["namespace"] or UNMAPPED
        row = per_ns.setdefault(ns, {"bytes": 0, "subvolumes": 0, "released_bytes": 0})
        row["bytes"] += sv["bytes_used"]
        row["subvolumes"] += 1
        if ref["phase"] == "Released":
            row["released_bytes"] += sv["bytes_used"]
    orphans.sort(key=lambda s: s["bytes_used"], reverse=True)
    return per_ns, orphans


def parse_ceph_time(raw):
    """Parse a ceph created_at ("2026-11-20 10:11:12" or ISO 8601) as UTC."""
    if not raw:
        return None
    text = str(raw).strip().replace("T", " ").rstrip("Z")
    text = text.split(".")[0].split("+")[0]
    try:
        return dt.datetime.strptime(text, "%Y-%m-%d %H:%M:%S").replace(tzinfo=dt.timezone.utc)
    except ValueError:
        return None


def deletable_orphans(orphans, now, min_age_days):
    """Orphans that are empty and older than min_age_days. Unknown age: kept."""
    out = []
    for sv in orphans:
        if sv["bytes_used"] != 0:
            continue
        created = parse_ceph_time(sv.get("created_at"))
        if created is None or now - created < dt.timedelta(days=min_age_days):
            continue
        out.append(sv)
    return out


def osd_fill(osd_df, warn_percent):
    """Summarise `ceph osd df -f json`: per-OSD utilization and the ones over warn."""
    nodes = (osd_df or {}).get("nodes") or []
    osds = sorted(
        ({"name": n.get("name", ""), "utilization": float(n.get("utilization", 0.0))} for n in nodes),
        key=lambda o: o["utilization"],
        reverse=True,
    )
    return {"osds": osds, "over_warn": [o for o in osds if o["utilization"] >= warn_percent]}


def pool_fill(df):
    """Summarise `ceph df -f json` pools: stored, max_avail and percent_used."""
    pools = []
    for p in (df or {}).get("pools") or []:
        st = p.get("stats") or {}
        pools.append({
            "name": p.get("name", ""),
            "stored": int(st.get("stored", st.get("bytes_used", 0))),
            "max_avail": int(st.get("max_avail", 0)),
            "percent_used": round(float(st.get("percent_used", 0.0)) * 100, 1),
        })
    pools.sort(key=lambda p: p["percent_used"], reverse=True)
    return pools


def human(n):
    n = float(n)
    for unit in ("B", "KiB", "MiB", "GiB", "TiB"):
        if abs(n) < 1024 or unit == "TiB":
            return f"{n:.0f} {unit}" if unit == "B" else f"{n:.1f} {unit}"
        n /= 1024
    return f"{n:.1f} TiB"


def summarize(per_ns, orphans, osds, pools, deleted, top_n):
    """Plain-text summary for the operator."""
    lines = ["CephFS usage report"]
    for p in pools[:3]:
        lines.append(f"pool {p['name']}: {p['percent_used']}% used, {human(p['stored'])} stored, {human(p['max_avail'])} free")
    if osds["over_warn"]:
        hot = ", ".join(f"{o['name']} {o['utilization']:.0f}%" for o in osds["over_warn"])
        lines.append(f"OSDs over warn: {hot}")
    total = sum(r["bytes"] for r in per_ns.values())
    lines.append(f"by namespace (top {top_n} of {len(per_ns)}, {human(total)} mapped):")
    ranked = sorted(per_ns.items(), key=lambda kv: kv[1]["bytes"], reverse=True)
    for ns, row in ranked[:top_n]:
        extra = f", {human(row['released_bytes'])} on Released PVs" if row["released_bytes"] else ""
        lines.append(f"  {ns}: {human(row['bytes'])} in {row['subvolumes']} volume(s){extra}")
    orphan_bytes = sum(o["bytes_used"] for o in orphans)
    lines.append(f"orphan subvolumes (no PV): {len(orphans)}, {human(orphan_bytes)}")
    for o in orphans[:5]:
        lines.append(f"  {o['fs']}/{o['group']}/{o['name']}: {human(o['bytes_used'])}, created {o.get('created_at', '?')}")
    if deleted:
        lines.append(f"deleted {len(deleted)} empty orphan subvolume(s) older than {ORPHAN_MIN_AGE_DAYS}d")
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# I/O: ceph CLI and the Kubernetes API
# ---------------------------------------------------------------------------

def ceph(*args):
    cmd = ["ceph", *CEPH_ARGS, *args, "--format", "json"]
    out = subprocess.run(cmd, check=True, capture_output=True, timeout=CEPH_TIMEOUT_S).stdout
    return json.loads(out or b"null")


def list_subvolumes():
    filesystems = [CEPH_FS] if CEPH_FS else [f["name"] for f in ceph("fs", "ls") or []]
    out = []
    for fs in filesystems:
        groups = [g["name"] for g in ceph("fs", "subvolumegroup", "ls", fs) or []]
        for group in groups:
            for sv in ceph("fs", "subvolume", "ls", fs, "--group_name", group) or []:
                name = sv["name"]
                try:
                    info = ceph("fs", "subvolume", "info", fs, name, "--group_name", group)
                except subprocess.CalledProcessError as err:
                    print(f"warn: subvolume info {fs}/{group}/{name}: {err}", file=sys.stderr)
                    continue
                out.append({
                    "fs": fs,
                    "group": group,
                    "name": name,
                    "bytes_used": int(info.get("bytes_used", 0) or 0),
                    "created_at": info.get("created_at", ""),
                })
    return out


def k8s(method, path, body=None):
    host = os.environ["KUBERNETES_SERVICE_HOST"]
    port = os.environ.get("KUBERNETES_SERVICE_PORT", "443")
    with open(os.path.join(SA_DIR, "token"), encoding="utf-8") as f:
        token = f.read().strip()
    ctx = ssl.create_default_context(cafile=os.path.join(SA_DIR, "ca.crt"))
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"https://{host}:{port}{path}", data=data, method=method)
    req.add_header("Authorization", f"Bearer {token}")
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, context=ctx, timeout=CEPH_TIMEOUT_S) as resp:
        return json.loads(resp.read() or b"null")


def write_configmap(summary, report):
    if not REPORT_NAMESPACE:
        return
    body = {
        "apiVersion": "v1",
        "kind": "ConfigMap",
        "metadata": {"name": REPORT_CONFIGMAP, "namespace": REPORT_NAMESPACE},
        "data": {"summary.txt": summary, "report.json": json.dumps(report, indent=1)},
    }
    base = f"/api/v1/namespaces/{REPORT_NAMESPACE}/configmaps"
    try:
        k8s("PUT", f"{base}/{REPORT_CONFIGMAP}", body)
    except urllib.error.HTTPError as err:
        if err.code != 404:
            raise
        k8s("POST", base, body)


def post_ntfy(summary, urgent):
    if not (NTFY_SERVER and NTFY_TOPIC):
        return
    req = urllib.request.Request(f"{NTFY_SERVER}/{NTFY_TOPIC}", data=summary.encode(), method="POST")
    req.add_header("Title", "CephFS usage report")
    req.add_header("Priority", "high" if urgent else "default")
    req.add_header("Tags", "floppy_disk")
    try:
        urllib.request.urlopen(req, timeout=NTFY_TIMEOUT_S).close()
    except (urllib.error.URLError, OSError) as err:
        print(f"warn: ntfy post failed: {err}", file=sys.stderr)


def main():
    now = dt.datetime.now(dt.timezone.utc)
    subvolumes = list_subvolumes()
    pvs = (k8s("GET", "/api/v1/persistentvolumes") or {}).get("items") or []
    per_ns, orphans = map_usage(subvolumes, pv_subvolume_index(pvs))
    osds = osd_fill(ceph("osd", "df"), OSD_WARN_PERCENT)
    pools = pool_fill(ceph("df", "detail"))

    deleted = []
    if DELETE_EMPTY_ORPHANS:
        for sv in deletable_orphans(orphans, now, ORPHAN_MIN_AGE_DAYS):
            try:
                subprocess.run(["ceph", *CEPH_ARGS, "fs", "subvolume", "rm", sv["fs"], sv["name"],
                                "--group_name", sv["group"]], check=True, capture_output=True, timeout=CEPH_TIMEOUT_S)
                deleted.append(sv)
            except subprocess.CalledProcessError as err:
                print(f"warn: removing empty orphan {sv['name']}: {err.stderr!r}", file=sys.stderr)

    summary = summarize(per_ns, orphans, osds, pools, deleted, TOP_N)
    report = {
        "generated_at": now.isoformat(),
        "namespaces": per_ns,
        "orphans": orphans,
        "osds": osds,
        "pools": pools,
        "deleted_orphans": deleted,
    }
    print(summary)
    write_configmap(summary, report)
    post_ntfy(summary, urgent=bool(osds["over_warn"]))
    return 0


if __name__ == "__main__":
    sys.exit(main())
