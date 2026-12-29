#!/usr/bin/env python3
"""Exercise the shipped Cline RUN commands without npm, network, or Docker.

#16667 made the Cline install tolerate transient registry failures with a
bounded retry loop. #24912 then locked the install to the committed lockfile
(src/deploy/cline): `npm ci` resolves no versions, so a fresh publish of a
cline dependency (ai@7.1.12/7.1.13 on 2026-12-17) — where npm advertises a
version before every registry replica serves its tarball — can no longer fail
the image builds. These tests pin both halves:

- the retry loop still retries transient failures and still fails closed;
- the install never takes the `npm install` resolution path, so the registry
  propagation window cannot break it (test_locked_install_survives...);
- the committed lockfile matches the CLINE_VERSION ARG and pins an integrity
  hash for every package, so nothing floats (drift + integrity tests).
"""

import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest


SRC = Path(__file__).resolve().parents[1]
LOCKFILE = SRC / "deploy" / "cline" / "package-lock.json"
DOCKERFILES = ("Dockerfile", "Dockerfile.contributor")
CACHE_CLEAN = "npm cache clean --force"
MOCKS = r'''
count=0
npm() {
    if [ "$1" = root ]; then echo /mock/node_modules; return 0; fi
    printf 'npm %s\n' "$*" >> "$CALL_LOG"
    count=$((count + 1))
    if [ "$1" = install ]; then
        # Fresh-resolution path: registry metadata already names the newly
        # published dependency version, but the tarball endpoint 404s on it
        # (the #24912 failure mode). This path never succeeds.
        echo 'npm error code ETARGET: No matching version found' >&2
        return 42
    fi
    if [ "$count" -le "$FAILURES" ]; then
        echo 'npm error code ECONNRESET: transient tarball fetch failure' >&2
        return 42
    fi
}
sleep() { echo "sleep $*" >> "$CALL_LOG"; }
ln() { echo "ln $*" >> "$CALL_LOG"; }
cline() { echo "cline $*" >> "$CALL_LOG"; return "$VERSION_STATUS"; }
'''


class ClineInstallRetryTest(unittest.TestCase):
    def run_install(self, dockerfile, failures, version_status=0):
        # Join Docker continuations, then run the actual RUN body under /bin/sh
        # just like the images. No copied retry implementation in this test.
        text = (SRC / dockerfile).read_text().replace("\\\n", " ")
        commands = [
            line.removeprefix("RUN ")
            for line in text.splitlines()
            if line.startswith("RUN ")
            and re.search(r"npm ci .*--prefix /opt/hive/cline", line)
        ]
        self.assertEqual(len(commands), 1, dockerfile)
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory) / "calls"
            log.touch()
            result = subprocess.run(
                ["/bin/sh", "-c", MOCKS + commands[0]],
                env={**os.environ, "CALL_LOG": str(log),
                     "FAILURES": str(failures),
                     "VERSION_STATUS": str(version_status)},
                capture_output=True, text=True, timeout=5,
            )
            calls = log.read_text().splitlines()
        return result, calls

    def test_install_retry_and_failure(self):
        for dockerfile in DOCKERFILES:
            # Includes success on the final allowed attempt and exhaustion.
            for failures in (0, 1, 3, 4):
                with self.subTest(dockerfile=dockerfile, failures=failures):
                    result, calls = self.run_install(dockerfile, failures)
                    self.assertEqual(result.returncode, 42 if failures == 4 else 0,
                                     result.stderr)
                    installs = [call for call in calls
                                if call.startswith("npm ") and call != CACHE_CLEAN]
                    self.assertEqual(len(installs), min(failures + 1, 4))
                    # hivecommons/hive#26172: the contributor image drops the
                    # download cache in the layer that filled it.
                    if dockerfile == "Dockerfile.contributor":
                        self.assertEqual(calls.count(CACHE_CLEAN),
                                         0 if failures == 4 else 1)
                    for install in installs:
                        self.assertEqual(install.split(), [
                            "npm", "ci", "--ignore-scripts", "--no-fund",
                            "--no-audit", "--prefix", "/opt/hive/cline",
                        ])
                    self.assertEqual(calls.count("sleep 60"), min(failures, 3))
                    self.assertEqual([call for call in calls if call.startswith("sleep ")],
                                     ["sleep 60"] * min(failures, 3))
                    post_install = [call for call in calls
                                    if call.startswith(("ln ", "cline "))]
                    self.assertEqual(post_install, [] if failures == 4 else [
                        "ln -sf /opt/hive/cline/node_modules/cline/bin/cline /usr/local/bin/cline",
                        "cline --version",
                    ])

    def test_version_failure_is_not_retried_or_masked(self):
        for dockerfile in DOCKERFILES:
            with self.subTest(dockerfile=dockerfile):
                result, calls = self.run_install(dockerfile, 0, version_status=17)
                self.assertEqual(result.returncode, 17, result.stderr)
                self.assertEqual(sum(call.startswith("npm ") for call in calls), 1)
                self.assertFalse(any(call.startswith("sleep ") for call in calls))

    def test_locked_install_survives_registry_propagation_window(self):
        """#24912: while npm metadata names a dependency version no replica
        serves yet, the locked install must succeed — it never resolves the
        floating version. The mocked npm fails every `npm install` outright,
        so a Dockerfile that regressed to `npm install cline@X` would fail
        here after exhausting its retries."""
        for dockerfile in DOCKERFILES:
            with self.subTest(dockerfile=dockerfile):
                result, calls = self.run_install(dockerfile, 0)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertFalse(
                    [call for call in calls if call.startswith("npm install")],
                    "locked install must not take the npm install resolution path")
                self.assertTrue(
                    [call for call in calls if call.startswith("npm ci")])

    def test_dockerfile_cline_version_matches_lockfile(self):
        lock = json.loads(LOCKFILE.read_text())
        pinned = lock["packages"]["node_modules/cline"]["version"]
        for dockerfile in DOCKERFILES:
            with self.subTest(dockerfile=dockerfile):
                text = (SRC / dockerfile).read_text()
                args = re.findall(r"^ARG CLINE_VERSION=(\S+)", text, re.M)
                self.assertEqual(args, [pinned],
                                 f"{dockerfile}: CLINE_VERSION {args} must match "
                                 f"the lockfile pin {pinned} — bump them together")
                # The drift check that fails the build when they diverge.
                self.assertRegex(
                    text,
                    r"RUN node -e .*package-lock\.json.*CLINE_VERSION",
                    f"{dockerfile}: missing the lockfile/ARG drift check")

    def test_lockfile_pins_integrity_for_every_package(self):
        """npm ci verifies each tarball against the lockfile's integrity
        hash; an entry without one would float to whatever the registry
        serves."""
        lock = json.loads(LOCKFILE.read_text())
        unpinned = [
            path
            for path, entry in lock["packages"].items()
            if path and "link" not in entry
            and not (entry.get("integrity", "").startswith("sha512-")
                     and entry.get("resolved", "").startswith("https://"))
        ]
        self.assertEqual(unpinned, [],
                         "lockfile entries without integrity+resolved: "
                         f"{unpinned[:10]}")


if __name__ == "__main__":
    unittest.main()
