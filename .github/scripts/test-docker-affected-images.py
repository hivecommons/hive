#!/usr/bin/env python3
"""Fail-closed cases for docker-affected-images.py against a tiny fixture tree."""
import json
import os
import subprocess
import sys
import tempfile
import unittest

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "docker-affected-images.py")
FILES = {
    "src/go.mod": "module github.com/hivecommons/hive\n",
    "src/crux/go.mod": "module github.com/hivecommons/hive/crux\n",
    "src/Dockerfile": "RUN go build -o /hive ./cmd/hive && \\\n    go build -o /bd ./cmd/bd\n",
    "src/Dockerfile.hub": "RUN go build -o /hive ./cmd/hive\n",
    "src/Dockerfile.contributor": "# go build ./nothing\nRUN go build -o /crux ./crux/cmd/crux\n",
    "src/Dockerfile.mx": "RUN go build -o /hive-mx ./cmd/hive-mx\n",
    "src/cmd/hive/main.go": 'package main\nimport (\n\t"fmt"\n\t"github.com/hivecommons/hive/pkg/a"\n)\n',
    "src/cmd/bd/main.go": "package main\n",
    "src/cmd/hive-mx/main.go": 'package main\nimport "github.com/hivecommons/hive/pkg/mxonly"\n',
    "src/crux/cmd/crux/main.go": 'package main\nimport "github.com/hivecommons/hive/crux/agent"\n',
    "src/crux/agent/a.go": "package agent\n",
    "src/pkg/a/a.go": 'package a\nimport "github.com/hivecommons/hive/pkg/b"\n',
    "src/pkg/b/b.go": "package b\n",
    "src/pkg/mxonly/m.go": "package mxonly\n",
    "src/pkg/unused/u.go": "package unused\n",
}


class DockerAffectedImages(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        for path, body in FILES.items():
            full = os.path.join(cls.tmp.name, path)
            os.makedirs(os.path.dirname(full), exist_ok=True)
            with open(full, "w", encoding="utf-8") as f:
                f.write(body)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def run_script(self, *changed):
        p = subprocess.run([sys.executable, SCRIPT], input="\n".join(changed), text=True, capture_output=True, cwd=self.tmp.name)
        return p.stdout.strip()

    def test_transitive_dependency_selects_dependents_only(self):
        self.assertEqual(self.run_script("src/pkg/b/b.go"), "hive hub")

    def test_leaf_only_one_image(self):
        self.assertEqual(self.run_script("src/pkg/mxonly/m.go"), "mx")
        self.assertEqual(self.run_script("src/crux/agent/a.go"), "contributor")

    def test_unreferenced_package_and_tests_and_docs_build_nothing(self):
        self.assertEqual(self.run_script("src/pkg/unused/u.go", "src/pkg/b/b_test.go", "docs/x.md"), "none")

    def test_paths_no_image_build_reads_build_nothing(self):
        for changed in ("src/docs/env-vars.md", ".claude/sessions/x.md", ".github/workflows/omp-smoke.yml"):
            self.assertEqual(self.run_script(changed, "src/pkg/unused/u.go"), "none", changed)

    def test_image_workflows_scripts_and_nested_paths_still_build(self):
        for changed in (".github/workflows/docker.yml", ".github/workflows/v2-ci.yml", ".github/workflows/integration-candidate.yml",
                        ".github/workflows/tagged-release.yml", ".github/workflows/x/y.yml", ".github/scripts/non-code-diff.sh",
                        ".github/actions/docker-base-registry/action.yml"):
            self.assertEqual(self.run_script(changed, "src/pkg/unused/u.go"), "all", changed)

    def test_anything_unprovable_builds_everything(self):
        for changed in ("src/Dockerfile", "src/go.mod", "src/pkg/b/data.json", "bin/hive-topic.sh",
                        ".github/workflows/docker.yml", "src/pkg/b/testdata/x.go"):
            self.assertEqual(self.run_script(changed, "src/pkg/unused/u.go"), "all", changed)
        self.assertEqual(self.run_script(), "all")

    def test_unreadable_dockerfile_builds_everything(self):
        os.rename(os.path.join(self.tmp.name, "src/Dockerfile.mx"), os.path.join(self.tmp.name, "src/Dockerfile.mx.bak"))
        try:
            self.assertEqual(self.run_script("src/pkg/unused/u.go"), "all")
        finally:
            os.rename(os.path.join(self.tmp.name, "src/Dockerfile.mx.bak"), os.path.join(self.tmp.name, "src/Dockerfile.mx"))


MULTIARCH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "docker-multiarch-needed.py")
PLAIN = "package a\n\nfunc A() {}\n"


class DockerMultiarchNeeded(unittest.TestCase):
    def run_gate(self, files, patches=None):
        """files: {path: body}; patches: {path: patch}, defaults to a clean one-line patch per .go file."""
        with tempfile.TemporaryDirectory() as tmp:
            for path, body in files.items():
                full = os.path.join(tmp, path)
                os.makedirs(os.path.dirname(full), exist_ok=True)
                with open(full, "w", encoding="utf-8") as f:
                    f.write(body)
            patches = {p: "@@ -1 +1 @@\n-func A() {}\n+func A() { _ = 1 }" for p in files} if patches is None else patches
            pj = os.path.join(tmp, "patches.jsonl")
            with open(pj, "w", encoding="utf-8") as f:
                for path, patch in patches.items():
                    f.write(json.dumps({"filename": path, "patch": patch}) + "\n")
            env = dict(os.environ, DIFF_PATCHES=pj)
            p = subprocess.run([sys.executable, MULTIARCH], input="\n".join(files), text=True, capture_output=True, cwd=tmp, env=env)
            return p.stdout.strip()

    def test_plain_go_and_tests_and_assets_skip(self):
        self.assertEqual(self.run_gate({"src/pkg/a/a.go": PLAIN, "src/pkg/a/a_test.go": PLAIN, "src/pkg/dashboard/static/x.js": "x"}), "skip")

    def test_arch_dependent_go_is_needed(self):
        for name, body in (("src/pkg/a/a_arm64.go", PLAIN), ("src/pkg/a/a_linux.go", PLAIN),
                           ("src/pkg/a/b.go", "//go:build linux\n" + PLAIN), ("src/pkg/a/c.go", PLAIN + 'import "unsafe"\n'),
                           ("src/pkg/a/d.go", PLAIN + "var _ = runtime.GOARCH\n")):
            self.assertEqual(self.run_gate({name: body}), "needed", name)

    def test_removed_constraint_is_caught_by_the_patch(self):
        patch = "@@ -1,2 +1 @@\n-//go:build linux\n package a"
        self.assertEqual(self.run_gate({"src/pkg/a/a.go": PLAIN}, {"src/pkg/a/a.go": patch}), "needed")

    def test_missing_patch_unreadable_file_and_recipe_paths_are_needed(self):
        self.assertEqual(self.run_gate({"src/pkg/a/a.go": PLAIN}, {}), "needed")
        self.assertEqual(self.run_gate({"src/pkg/a/a.go": PLAIN}, {"src/pkg/a/a.go": None}), "needed")
        for path in ("src/Dockerfile", "src/Dockerfile.relays", "src/go.mod", "src/go.sum", "bin/hive-gh.sh", "config/backends.conf",
                     ".github/workflows/docker.yml", ".github/scripts/docker-multiarch-needed.py", "src/deploy/entrypoint.sh"):
            self.assertEqual(self.run_gate({path: "x"}, {path: "@@"}), "needed", path)
        self.assertEqual(subprocess.run([sys.executable, MULTIARCH], input="src/gone.go", text=True, capture_output=True).stdout.strip(), "needed")


if __name__ == "__main__":
    unittest.main()
