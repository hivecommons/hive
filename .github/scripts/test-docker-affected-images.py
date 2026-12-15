#!/usr/bin/env python3
"""Fail-closed cases for docker-affected-images.py against a tiny fixture tree."""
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


if __name__ == "__main__":
    unittest.main()
