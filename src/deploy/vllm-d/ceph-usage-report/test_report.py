"""Unit tests for report.py's pure logic (hivecommons/hive#20927).

Run: python3 -m unittest discover -s src/deploy/vllm-d/ceph-usage-report -p 'test_*.py'
"""

import datetime as dt
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import report  # noqa: E402

DRIVER = "openshift-storage.cephfs.csi.ceph.com"
NOW = dt.datetime(2026, 12, 1, 12, 0, 0, tzinfo=dt.timezone.utc)


def pv(name, sub=None, ns="team-a", claim="data", phase="Bound", driver=DRIVER, root_path=None):
    attrs = {}
    if sub:
        attrs["subvolumeName"] = sub
    if root_path:
        attrs["rootPath"] = root_path
    spec = {"csi": {"driver": driver, "volumeAttributes": attrs}, "persistentVolumeReclaimPolicy": "Delete"}
    if ns:
        spec["claimRef"] = {"namespace": ns, "name": claim}
    return {"metadata": {"name": name}, "spec": spec, "status": {"phase": phase}}


def sv(name, used, created="2026-11-01 00:00:00", group="csi", fs="ocs-storagecluster-cephfilesystem"):
    return {"fs": fs, "group": group, "name": name, "bytes_used": used, "created_at": created}


class PVSubvolumeMappingTest(unittest.TestCase):
    def test_maps_subvolume_to_claim_namespace(self):
        index = report.pv_subvolume_index([
            pv("pv-1", "csi-vol-1", ns="team-a"),
            pv("pv-2", "csi-vol-2", ns="team-b", phase="Released"),
        ])
        self.assertEqual(index["csi-vol-1"]["namespace"], "team-a")
        self.assertEqual(index["csi-vol-1"]["pv"], "pv-1")
        self.assertEqual(index["csi-vol-2"]["phase"], "Released")

    def test_ignores_non_cephfs_and_unnamed_volumes(self):
        index = report.pv_subvolume_index([
            pv("rbd", "csi-vol-x", driver="openshift-storage.rbd.csi.ceph.com"),
            pv("nfs", None),
            {"metadata": {"name": "hostpath"}, "spec": {}},
        ])
        self.assertEqual(index, {})

    def test_static_pv_root_path_is_referenced(self):
        index = report.pv_subvolume_index([
            pv("static", None, root_path="/volumes/csi/csi-vol-static/0b1c"),
        ])
        self.assertIn("csi-vol-static", index)

    def test_usage_per_namespace_and_orphans(self):
        index = report.pv_subvolume_index([
            pv("pv-1", "csi-vol-1", ns="team-a"),
            pv("pv-2", "csi-vol-2", ns="team-a"),
            pv("pv-3", "csi-vol-3", ns="team-b", phase="Released"),
            pv("pv-4", "csi-vol-4", ns=None),
        ])
        per_ns, orphans = report.map_usage([
            sv("csi-vol-1", 100),
            sv("csi-vol-2", 50),
            sv("csi-vol-3", 70),
            sv("csi-vol-4", 5),
            sv("csi-vol-orphan-big", 900),
            sv("csi-vol-orphan-small", 1),
        ], index)
        self.assertEqual(per_ns["team-a"], {"bytes": 150, "subvolumes": 2, "released_bytes": 0})
        self.assertEqual(per_ns["team-b"], {"bytes": 70, "subvolumes": 1, "released_bytes": 70})
        self.assertEqual(per_ns[report.UNMAPPED]["bytes"], 5)
        self.assertEqual([o["name"] for o in orphans], ["csi-vol-orphan-big", "csi-vol-orphan-small"])


class OrphanDeletionTest(unittest.TestCase):
    def test_only_empty_and_old_orphans_are_deletable(self):
        orphans = [
            sv("empty-old", 0, created="2026-11-01 00:00:00"),
            sv("empty-young", 0, created="2026-11-29 00:00:00"),
            sv("full-old", 10, created="2026-01-01 00:00:00"),
            sv("empty-unknown-age", 0, created=""),
            sv("empty-iso", 0, created="2026-10-01T08:00:00.123Z"),
        ]
        got = [o["name"] for o in report.deletable_orphans(orphans, NOW, 7)]
        self.assertEqual(got, ["empty-old", "empty-iso"])

    def test_age_floor_cannot_be_lowered(self):
        self.assertGreaterEqual(report.ORPHAN_MIN_AGE_DAYS, report.ORPHAN_MIN_AGE_FLOOR_DAYS)

    def test_deletion_is_off_by_default(self):
        if "DELETE_EMPTY_ORPHANS" not in os.environ:
            self.assertFalse(report.DELETE_EMPTY_ORPHANS)


class FillAndSummaryTest(unittest.TestCase):
    def test_osd_and_pool_fill(self):
        osds = report.osd_fill({"nodes": [
            {"name": "osd.0", "utilization": 86.2},
            {"name": "osd.1", "utilization": 40.0},
        ]}, 75)
        self.assertEqual([o["name"] for o in osds["over_warn"]], ["osd.0"])
        pools = report.pool_fill({"pools": [
            {"name": "data", "stats": {"stored": 3 * report.GIB, "max_avail": report.GIB, "percent_used": 0.9}},
            {"name": "meta", "stats": {"stored": 1, "max_avail": report.GIB, "percent_used": 0.01}},
        ]})
        self.assertEqual(pools[0]["name"], "data")
        self.assertEqual(pools[0]["percent_used"], 90.0)

    def test_summary_names_top_namespaces_and_orphans(self):
        per_ns = {"team-a": {"bytes": 5 * report.GIB, "subvolumes": 2, "released_bytes": report.GIB},
                  "team-b": {"bytes": report.GIB, "subvolumes": 1, "released_bytes": 0}}
        orphans = [sv("csi-vol-o", 2 * report.GIB)]
        osds = {"osds": [], "over_warn": [{"name": "osd.3", "utilization": 88.0}]}
        text = report.summarize(per_ns, orphans, osds, [], [], 1)
        self.assertIn("team-a: 5.0 GiB in 2 volume(s), 1.0 GiB on Released PVs", text)
        self.assertNotIn("team-b", text)  # top 1 only
        self.assertIn("orphan subvolumes (no PV): 1, 2.0 GiB", text)
        self.assertIn("osd.3 88%", text)

    def test_parse_ceph_time(self):
        self.assertEqual(report.parse_ceph_time("2026-11-20 10:11:12"),
                         dt.datetime(2026, 11, 20, 10, 11, 12, tzinfo=dt.timezone.utc))
        self.assertIsNone(report.parse_ceph_time("not a time"))
        self.assertIsNone(report.parse_ceph_time(None))

    def test_human(self):
        self.assertEqual(report.human(512), "512 B")
        self.assertEqual(report.human(3 * report.GIB), "3.0 GiB")


if __name__ == "__main__":
    unittest.main()
