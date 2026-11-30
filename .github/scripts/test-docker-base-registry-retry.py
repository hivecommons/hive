#!/usr/bin/env python3
"""Hermetic tests for the mirror.gcr.io 429 build retry (#20622).

No docker, no network: the build and `docker buildx history` are fakes fed
buildx output excerpts from real 2026-11-30 failures.

    python3 .github/scripts/test-docker-base-registry-retry.py
"""

import contextlib
import io
import os
import re
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import docker_base_registry_retry as retry  # noqa: E402

ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
MIRROR = retry.MIRROR_REGISTRY
FALLBACK = retry.FALLBACK_REGISTRY
GOLANG_PIN = "golang:1.27-alpine@sha256:f2c872bcee949b7be9c490efd02b48a8a2fbf947cdf533f1c58525ec9d8170fd"

# docker (mx) / build: a blob GET that the HEAD probe had already passed.
MIRROR_GET_429 = """\
#6 [builder 1/9] FROM mirror.gcr.io/library/golang:1.27-alpine@sha256:f2c872bc
#13 ERROR: failed to copy: httpReadSeeker: failed open: unexpected status from GET request to https://mirror.gcr.io/v2/library/golang/blobs/sha256:f958af8e7f90ce12ddac2700a2df281beed4dcaaca981f271c930168b9f0d191: 429 Too Many Requests
ERROR: failed to build: failed to solve: failed to compute cache key: failed to copy: httpReadSeeker: failed open: unexpected status from GET request to https://mirror.gcr.io/v2/library/golang/blobs/sha256:f958af8e7f90ce12ddac2700a2df281beed4dcaaca981f271c930168b9f0d191: 429 Too Many Requests
"""

# docker (mx): the mirror redirects the blob to its download endpoint.
MIRROR_DOWNLOAD_429 = """\
#6 ERROR: failed to copy: httpReadSeeker: failed open: unexpected status from GET request to https://mirror.gcr.io/artifacts-downloads/namespaces/artifact-registry-docker-cache/repositories/virtual-docker/downloads/aBI9fZf5TFZ99ASK: 429 Too Many Requests
"""

# build-contributor: metadata resolution fails after a blob 429.
RESOLVE_METADATA_429 = f"""\
#2 [internal] load metadata for mirror.gcr.io/library/{GOLANG_PIN}
ERROR: failed to build: failed to solve: mirror.gcr.io/library/{GOLANG_PIN}: failed to resolve source metadata for mirror.gcr.io/library/{GOLANG_PIN}: failed to copy: httpReadSeeker: failed open: unexpected status from GET request to https://mirror.gcr.io/v2/library/golang/blobs/sha256:cbda0ba1364e4161bddf7f15145290ea58d13762ab26e6e40ff6992fecb6618f: 429 Too Many Requests
toomanyrequests: Quota exceeded for quota metric 'Requests per project in the US multi-region'.
"""

# Same failure with the 429 body only on the line after the resolve error.
RESOLVE_METADATA_NEXT_LINE = f"""\
ERROR: failed to solve: failed to resolve source metadata for mirror.gcr.io/library/{GOLANG_PIN}: unexpected status code
toomanyrequests: Quota exceeded for quota metric 'Requests per project in the US multi-region'.
"""

# docker.io throttled us: the mirror is not the cause, a retry there is pointless.
DOCKER_IO_429 = """\
#4 ERROR: failed to copy: httpReadSeeker: failed open: unexpected status from GET request to https://registry-1.docker.io/v2/library/golang/blobs/sha256:f958af8e7f90ce12ddac2700a2df281beed4dcaaca981f271c930168b9f0d191: 429 Too Many Requests
toomanyrequests: You have reached your unauthenticated pull rate limit.
"""

# A real build error that happens to run on a mirror-based build.
UNRELATED_ERROR = """\
#6 [builder 1/9] FROM mirror.gcr.io/library/golang:1.27-alpine@sha256:f2c872bc
#21 [builder 7/9] RUN go build -o /hive ./cmd/hive
#21 12.3 cmd/hive/main.go:42:2: undefined: doesNotExist
#21 ERROR: process "/bin/sh -c go build -o /hive ./cmd/hive" did not complete successfully: exit code: 1
ERROR: failed to build: failed to solve: process "/bin/sh -c go build -o /hive ./cmd/hive" did not complete successfully: exit code: 1
"""

# A missing blob on the mirror (#13300) is the probe's job, not a 429 retry.
MIRROR_RESOLVE_NOT_FOUND = f"""\
ERROR: failed to solve: failed to resolve source metadata for mirror.gcr.io/library/{GOLANG_PIN}: not found
#9 ERROR: rpc error: code = Unknown desc = 429 Too Many Requests from the go module proxy
"""

SUCCESS = """\
#6 [builder 1/9] FROM mirror.gcr.io/library/golang:1.27-alpine@sha256:f2c872bc
#30 exporting to image
#30 DONE 2.1s
"""


class Env:
    """Temporarily set env vars and capture GITHUB_ENV / GITHUB_OUTPUT."""

    def __init__(self, base_registry):
        self.base_registry = base_registry
        self.dir = tempfile.TemporaryDirectory()
        self.env_file = os.path.join(self.dir.name, "env")
        self.out_file = os.path.join(self.dir.name, "out")

    def __enter__(self):
        self.saved = {k: os.environ.get(k) for k in ("BASE_REGISTRY", "GITHUB_ENV", "GITHUB_OUTPUT")}
        os.environ["BASE_REGISTRY"] = self.base_registry
        os.environ["GITHUB_ENV"] = self.env_file
        os.environ["GITHUB_OUTPUT"] = self.out_file
        return self

    def __exit__(self, *exc):
        for key, value in self.saved.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        self.dir.cleanup()

    def read(self, path):
        if not os.path.exists(path):
            return ""
        with open(path, encoding="utf-8") as fh:
            return fh.read()


class FakeBuild:
    """Stands in for `docker buildx build`: replays one output per call."""

    def __init__(self, *results):
        self.results = list(results)
        self.calls = []

    def __call__(self, cmd):
        self.calls.append(list(cmd))
        return self.results.pop(0)


def build_cmd(registry):
    return ["docker", "buildx", "build", "--load", "--build-arg", f"BASE_REGISTRY={registry}",
            "-f", "src/Dockerfile.mx", "-t", "hive-ci-mx:test", "."]


def quiet(fn, *args, **kwargs):
    with contextlib.redirect_stdout(io.StringIO()):
        return fn(*args, **kwargs)


class DecisionTests(unittest.TestCase):
    def test_mirror_get_429_retries(self):
        self.assertTrue(retry.should_retry(MIRROR_GET_429, MIRROR))

    def test_mirror_download_redirect_429_retries(self):
        self.assertTrue(retry.should_retry(MIRROR_DOWNLOAD_429, MIRROR))

    def test_resolve_source_metadata_after_blob_429_retries(self):
        self.assertTrue(retry.should_retry(RESOLVE_METADATA_429, MIRROR))

    def test_resolve_source_metadata_with_429_on_next_line_retries(self):
        self.assertTrue(retry.should_retry(RESOLVE_METADATA_NEXT_LINE, MIRROR))

    def test_docker_io_429_does_not_retry(self):
        self.assertFalse(retry.should_retry(DOCKER_IO_429, MIRROR))
        self.assertFalse(retry.should_retry(DOCKER_IO_429, FALLBACK))

    def test_unrelated_error_does_not_retry(self):
        self.assertFalse(retry.should_retry(UNRELATED_ERROR, MIRROR))

    def test_mirror_not_found_with_unrelated_429_does_not_retry(self):
        self.assertFalse(retry.should_retry(MIRROR_RESOLVE_NOT_FOUND, MIRROR))

    def test_success_output_does_not_retry(self):
        self.assertFalse(retry.should_retry(SUCCESS, MIRROR))

    def test_never_retries_once_already_on_fallback(self):
        for output in (MIRROR_GET_429, RESOLVE_METADATA_429):
            self.assertFalse(retry.should_retry(output, FALLBACK))

    def test_decide_cli_exit_codes(self):
        with tempfile.NamedTemporaryFile("w", delete=False, suffix=".log") as fh:
            fh.write(MIRROR_GET_429)
        try:
            with Env(MIRROR):
                self.assertEqual(quiet(retry.main, ["decide", fh.name]), retry.EXIT_RETRY)
            with Env(FALLBACK):
                self.assertEqual(quiet(retry.main, ["decide", fh.name]), retry.EXIT_NO_RETRY)
        finally:
            os.unlink(fh.name)


class RunTests(unittest.TestCase):
    def test_mirror_429_retries_once_on_docker_io_and_exports_it(self):
        fake = FakeBuild((1, MIRROR_GET_429), (0, SUCCESS))
        with Env(MIRROR) as env:
            status = quiet(retry.cmd_run, ["--", *build_cmd(MIRROR)], runner=fake)
            self.assertEqual(status, 0)
            self.assertEqual(fake.calls, [build_cmd(MIRROR), build_cmd(FALLBACK)])
            self.assertEqual(env.read(env.env_file), f"BASE_REGISTRY={FALLBACK}\n")

    def test_resolve_metadata_429_retries(self):
        fake = FakeBuild((1, RESOLVE_METADATA_429), (0, SUCCESS))
        with Env(MIRROR):
            self.assertEqual(quiet(retry.cmd_run, build_cmd(MIRROR), runner=fake), 0)
        self.assertEqual(len(fake.calls), 2)

    def test_retry_failure_is_reported_not_retried_again(self):
        fake = FakeBuild((1, MIRROR_GET_429), (7, MIRROR_GET_429))
        with Env(MIRROR):
            self.assertEqual(quiet(retry.cmd_run, build_cmd(MIRROR), runner=fake), 7)
        self.assertEqual(len(fake.calls), 2)

    def test_unrelated_failure_keeps_its_status_and_does_not_retry(self):
        fake = FakeBuild((3, UNRELATED_ERROR))
        with Env(MIRROR) as env:
            self.assertEqual(quiet(retry.cmd_run, build_cmd(MIRROR), runner=fake), 3)
            self.assertEqual(env.read(env.env_file), "")
        self.assertEqual(len(fake.calls), 1)

    def test_docker_io_429_does_not_retry(self):
        fake = FakeBuild((1, DOCKER_IO_429))
        with Env(FALLBACK):
            self.assertEqual(quiet(retry.cmd_run, build_cmd(FALLBACK), runner=fake), 1)
        self.assertEqual(len(fake.calls), 1)

    def test_success_runs_once(self):
        fake = FakeBuild((0, SUCCESS))
        with Env(MIRROR) as env:
            self.assertEqual(quiet(retry.cmd_run, build_cmd(MIRROR), runner=fake), 0)
            self.assertEqual(env.read(env.env_file), "")
        self.assertEqual(len(fake.calls), 1)

    def test_no_base_registry_arg_means_no_retry(self):
        cmd = ["docker", "buildx", "build", "-f", "src/Dockerfile.mx", "."]
        fake = FakeBuild((1, MIRROR_GET_429))
        with Env(MIRROR):
            self.assertEqual(quiet(retry.cmd_run, cmd, runner=fake), 1)
        self.assertEqual(len(fake.calls), 1)

    def test_swap_only_touches_the_base_registry_arg(self):
        args = ["--build-arg", f"BASE_REGISTRY={MIRROR}", f"--build-arg=BASE_REGISTRY={MIRROR}",
                "--build-arg", "GIT_HASH=abc", "-t", f"{MIRROR}/x"]
        swapped, changed = retry.swap_base_registry(args, MIRROR, FALLBACK)
        self.assertTrue(changed)
        self.assertEqual(swapped, ["--build-arg", f"BASE_REGISTRY={FALLBACK}",
                                   f"--build-arg=BASE_REGISTRY={FALLBACK}",
                                   "--build-arg", "GIT_HASH=abc", "-t", f"{MIRROR}/x"])


class BuildxHistoryTests(unittest.TestCase):
    def test_mirror_429_sets_retry_output_and_env(self):
        with Env(MIRROR) as env:
            status = quiet(retry.cmd_buildx_history, [], reader=lambda: MIRROR_GET_429)
            self.assertEqual(status, retry.EXIT_RETRY)
            self.assertEqual(env.read(env.env_file), f"BASE_REGISTRY={FALLBACK}\n")
            self.assertEqual(env.read(env.out_file), "retry=true\n")

    def test_resolve_metadata_429_sets_retry(self):
        with Env(MIRROR) as env:
            self.assertEqual(quiet(retry.cmd_buildx_history, [], reader=lambda: RESOLVE_METADATA_429),
                             retry.EXIT_RETRY)
            self.assertEqual(env.read(env.out_file), "retry=true\n")

    def test_other_failures_fail_the_job(self):
        for output, registry in ((UNRELATED_ERROR, MIRROR), (DOCKER_IO_429, MIRROR),
                                 (MIRROR_GET_429, FALLBACK), ("", MIRROR)):
            with self.subTest(registry=registry, output=output[:40]):
                with Env(registry) as env:
                    status = quiet(retry.cmd_buildx_history, [], reader=lambda o=output: o)
                    self.assertEqual(status, retry.EXIT_NO_RETRY)
                    self.assertEqual(env.read(env.env_file), "")
                    self.assertEqual(env.read(env.out_file), "")


class DigestPinTests(unittest.TestCase):
    """The fallback only swaps the registry prefix: every FROM that uses
    BASE_REGISTRY must stay pinned to an @sha256 manifest-list digest, so the
    docker.io retry builds from the same digests as the mirror."""

    FROM = re.compile(r"^FROM\s+(?:--platform=\S+\s+)?(\S+)", re.MULTILINE)

    def test_every_base_registry_from_is_digest_pinned(self):
        src = os.path.join(ROOT, "src")
        dockerfiles = sorted(n for n in os.listdir(src) if n.startswith("Dockerfile"))
        self.assertTrue(dockerfiles)
        seen = 0
        for name in dockerfiles:
            with open(os.path.join(src, name), encoding="utf-8") as fh:
                text = fh.read()
            for image in self.FROM.findall(text):
                if not image.startswith("${BASE_REGISTRY}/"):
                    continue
                seen += 1
                self.assertRegex(image, r"@sha256:[0-9a-f]{64}$", f"{name}: {image}")
        self.assertGreater(seen, 0)

    def test_probe_images_match_the_dockerfile_pins(self):
        action = os.path.join(ROOT, ".github", "actions", "docker-base-registry", "action.yml")
        with open(action, encoding="utf-8") as fh:
            probed = set(re.findall(r"^\s+([a-z][\w.-]*:[\w.-]+@sha256:[0-9a-f]{64})\s*$", fh.read(), re.MULTILINE))
        self.assertTrue(probed)
        pinned = set()
        src = os.path.join(ROOT, "src")
        for name in os.listdir(src):
            if name.startswith("Dockerfile"):
                with open(os.path.join(src, name), encoding="utf-8") as fh:
                    pinned.update(re.findall(r"\$\{BASE_REGISTRY\}/(\S+@sha256:[0-9a-f]{64})", fh.read()))
        self.assertEqual(pinned, probed)


class WorkflowWiringTests(unittest.TestCase):
    """Every build that takes BASE_REGISTRY goes through this script."""

    WORKFLOWS = ("docker.yml", "v2-ci.yml", "cli-pin-bump.yml")

    def read(self, name):
        with open(os.path.join(ROOT, ".github", "workflows", name), encoding="utf-8") as fh:
            return fh.read()

    def test_run_step_builds_use_the_wrapper(self):
        for name in self.WORKFLOWS:
            for line in self.read(name).splitlines():
                if re.search(r"docker (buildx )?build\b", line) and "BASE_REGISTRY" in line:
                    self.assertIn("docker_base_registry_retry.py run --", line, f"{name}: {line.strip()}")

    def test_build_push_action_steps_have_a_decided_retry(self):
        for name in self.WORKFLOWS:
            text = self.read(name)
            steps = re.split(r"\n(?=      - )", text)
            for index, step in enumerate(steps):
                if "docker/build-push-action@" not in step or "BASE_REGISTRY=" not in step:
                    continue
                if "target:" in step or "steps.build_mirror_retry.outputs.retry" in step:
                    # Warm-cache steps (continue-on-error by design) and the
                    # retry copies themselves.
                    continue
                with self.subTest(workflow=name, step=step.splitlines()[0].strip()):
                    self.assertIn("continue-on-error: true", step)
                    decide = steps[index + 1]
                    self.assertIn("docker_base_registry_retry.py buildx-history", decide)
                    again = steps[index + 2]
                    self.assertIn("steps.build_mirror_retry.outputs.retry == 'true'", again)
                    self.assertIn("docker/build-push-action@", again)


if __name__ == "__main__":
    unittest.main(verbosity=2)
