#!/usr/bin/env python3
"""Retry an image build once on docker.io when mirror.gcr.io throttles it (#20622).

.github/actions/docker-base-registry picks BASE_REGISTRY once, before the
build, by sending HEAD to every base-image blob. Rate limiting that starts
after that probe still fails the build's own GET with
"429 Too Many Requests", and no fallback was left. This script is the one
place that decides whether a failed build was that, and nothing else.

The retry only swaps the registry prefix. src/Dockerfile* pin every base
image as ${BASE_REGISTRY}/<image>@sha256:<manifest-list digest>, and the
manifest lists are identical on mirror.gcr.io and docker.io, so the retried
build pulls the same digest-pinned content.

Modes:

  decide FILE
      Exit 0 when the buildx output in FILE is a mirror.gcr.io 429, else 1.

  run -- CMD [ARG ...]
      Run CMD (a `docker build` / `docker buildx build` that passes
      `--build-arg BASE_REGISTRY=<mirror>`). If it fails with a mirror 429,
      export BASE_REGISTRY=docker.io/library to $GITHUB_ENV and run CMD once
      more with that build arg swapped. Any other failure exits with CMD's
      own status, unretried.

  buildx-history
      For a failed docker/build-push-action step (continue-on-error): read
      the latest build record on the current builder. On a mirror 429,
      export BASE_REGISTRY=docker.io/library to $GITHUB_ENV and retry=true to
      $GITHUB_OUTPUT, so a following copy of the build step can run once
      more. Any other failure exits 1, which fails the job as before.
"""

import os
import re
import subprocess
import sys
import tempfile

MIRROR_HOST = "mirror.gcr.io"
MIRROR_REGISTRY = "mirror.gcr.io/library"
FALLBACK_REGISTRY = "docker.io/library"
BUILD_ARG_NAME = "BASE_REGISTRY"
TOO_MANY_REQUESTS = "429 Too Many Requests"
TOO_MANY_REQUESTS_CODE = "toomanyrequests"
RESOLVE_MIRROR_METADATA = "failed to resolve source metadata for " + MIRROR_HOST
# How many lines after a "failed to resolve source metadata" line may carry
# its 429 body (BuildKit prints the registry's "toomanyrequests: ..." error on
# the next line).
RESOLVE_CONTEXT_LINES = 1

EXIT_RETRY = 0
EXIT_NO_RETRY = 1
EXIT_USAGE = 2

_MIRROR_URL = re.compile(r"(?:https?://|\b)" + re.escape(MIRROR_HOST) + r"[/:\s]")


def _names_mirror(line):
    return bool(_MIRROR_URL.search(line + " "))


def mirror_429_reason(output):
    """Return why `output` is a retryable mirror.gcr.io 429, or "" if it is not.

    Retryable only when the 429 is attributed to mirror.gcr.io itself:
      * one line names mirror.gcr.io and carries "429 Too Many Requests"
        (the blob/download GET form), or
      * a "failed to resolve source metadata for mirror.gcr.io/..." line
        carries, or is directly followed by, the 429 / toomanyrequests body.
    A docker.io (or any other registry) 429, or an unrelated build error,
    is never retryable.
    """
    lines = output.splitlines()
    for index, line in enumerate(lines):
        if TOO_MANY_REQUESTS in line and _names_mirror(line):
            return "mirror.gcr.io answered 429 Too Many Requests during the build"
        if RESOLVE_MIRROR_METADATA in line:
            # The 429 must belong to this error: on the same line, or as the
            # registry's "toomanyrequests: ..." body printed right after it.
            following = lines[index + 1:index + 1 + RESOLVE_CONTEXT_LINES]
            if TOO_MANY_REQUESTS_CODE in line or any(
                    nxt.lstrip().startswith(TOO_MANY_REQUESTS_CODE + ":") for nxt in following):
                return "failed to resolve source metadata on mirror.gcr.io after a 429"
    return ""


def should_retry(output, base_registry):
    """Retry only a mirror build that failed on a mirror 429."""
    if base_registry != MIRROR_REGISTRY:
        return ""
    return mirror_429_reason(output)


def swap_base_registry(args, current, replacement):
    """Swap the BASE_REGISTRY build arg; return (new_args, swapped)."""
    plain = f"{BUILD_ARG_NAME}={current}"
    inline = f"--build-arg={plain}"
    swapped = False
    out = []
    for arg in args:
        if arg == plain:
            out.append(f"{BUILD_ARG_NAME}={replacement}")
            swapped = True
        elif arg == inline:
            out.append(f"--build-arg={BUILD_ARG_NAME}={replacement}")
            swapped = True
        else:
            out.append(arg)
    return out, swapped


def _append(path_var, line):
    path = os.environ.get(path_var, "")
    if not path:
        return
    with open(path, "a", encoding="utf-8") as fh:
        fh.write(line + "\n")


def _export_fallback():
    _append("GITHUB_ENV", f"{BUILD_ARG_NAME}={FALLBACK_REGISTRY}")


def _run_tee(cmd):
    """Run cmd, echoing its combined output, and return (status, output)."""
    with tempfile.TemporaryFile(mode="w+b") as buf:
        proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        for chunk in iter(lambda: proc.stdout.read1(65536), b""):
            sys.stdout.buffer.write(chunk)
            sys.stdout.buffer.flush()
            buf.write(chunk)
        status = proc.wait()
        buf.seek(0)
        return status, buf.read().decode("utf-8", errors="replace")


def cmd_decide(argv):
    if len(argv) != 1:
        print("usage: docker_base_registry_retry.py decide FILE", file=sys.stderr)
        return EXIT_USAGE
    with open(argv[0], encoding="utf-8", errors="replace") as fh:
        output = fh.read()
    reason = should_retry(output, os.environ.get(BUILD_ARG_NAME, MIRROR_REGISTRY))
    print(reason or "not a mirror.gcr.io 429; no retry")
    return EXIT_RETRY if reason else EXIT_NO_RETRY


def cmd_run(argv, runner=_run_tee):
    if argv[:1] == ["--"]:
        argv = argv[1:]
    if not argv:
        print("usage: docker_base_registry_retry.py run -- CMD [ARG ...]", file=sys.stderr)
        return EXIT_USAGE
    status, output = runner(argv)
    if status == 0:
        return 0
    current = os.environ.get(BUILD_ARG_NAME, "")
    reason = should_retry(output, current)
    if not reason:
        return status
    retry_args, swapped = swap_base_registry(argv, current, FALLBACK_REGISTRY)
    if not swapped:
        print(f"::warning::{reason}, but the command has no {BUILD_ARG_NAME}={current} build arg to swap; not retrying")
        return status
    print(f"::warning::{reason}; retrying once with {BUILD_ARG_NAME}={FALLBACK_REGISTRY} (same @sha256 pins)")
    _export_fallback()
    status, _ = runner(retry_args)
    return status


def _buildx_history_output():
    parts = []
    for sub in (["inspect"], ["logs"]):
        try:
            proc = subprocess.run(
                ["docker", "buildx", "history", *sub],
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False,
            )
        except OSError as exc:
            parts.append(f"docker buildx history {sub[0]} unavailable: {exc}")
            continue
        parts.append(proc.stdout.decode("utf-8", errors="replace"))
    return "\n".join(parts)


def cmd_buildx_history(argv, reader=_buildx_history_output):
    if argv:
        print("usage: docker_base_registry_retry.py buildx-history", file=sys.stderr)
        return EXIT_USAGE
    current = os.environ.get(BUILD_ARG_NAME, "")
    reason = should_retry(reader(), current)
    if not reason:
        print(f"::error::The image build failed and it was not a {MIRROR_HOST} 429 "
              f"(BASE_REGISTRY={current}); not retrying. See the build step above.")
        return EXIT_NO_RETRY
    print(f"::warning::{reason}; retrying the build once with {BUILD_ARG_NAME}={FALLBACK_REGISTRY} (same @sha256 pins)")
    _export_fallback()
    _append("GITHUB_OUTPUT", "retry=true")
    return EXIT_RETRY


def main(argv):
    # Keep our ::warning:: lines in order with the build output we relay.
    if hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(line_buffering=True)
    modes = {"decide": cmd_decide, "run": cmd_run, "buildx-history": cmd_buildx_history}
    if not argv or argv[0] not in modes:
        print(__doc__, file=sys.stderr)
        return EXIT_USAGE
    return modes[argv[0]](argv[1:])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
