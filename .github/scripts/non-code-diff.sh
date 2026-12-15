#!/usr/bin/env bash
# Non-code diff classification for pull requests.
#
# Usage (changed paths, one per line, on stdin):
#   non-code-diff.sh < changed-files.txt
#
# Prints `non-code` when every changed path is provably outside the Go and
# runtime surface, so the heavy PR lanes (Go test shards, coverage, build-go,
# the docker image matrix, the Go security scans) may report success without
# running. Prints `code` otherwise. The verdict is an ALLOWLIST: anything not
# matched below, an empty input, or an unreadable input is `code`, so the
# classification fails closed toward running exactly like
# affected-go-packages.sh does.
#
# What is provably non-code (keep this list short and verified):
#   changelog.d/**, CHANGELOG.md   release notes; read by no test or build.
#   docs/**                        root docs tree; affected-go-packages.sh
#                                  already treats it as never read by Go tests,
#                                  and the documented Compose quick start it
#                                  contains stays covered by the contract lanes
#                                  in v2-ci.yml, which this verdict never gates.
#   *.md outside src/              repo-root and .github markdown (README.md,
#                                  UPGRADE.md, templates). Markdown INSIDE
#                                  src/ is deliberately NOT safe: Go tests read
#                                  it across packages (pkg/config's
#                                  env-vars.md parity walk, cmd/hive's docs
#                                  assertions), so it stays `code`.
#   src/deploy/ci-runners/lke/**   self-hosted runner pool provisioning (helm
#                                  values, terraform, pool READMEs). No Go test
#                                  reads it and no Dockerfile copies it; the
#                                  pkg/config tests that pin CI-runner files
#                                  read src/deploy/ci-runners/Dockerfile and
#                                  runner-image-patch.yaml, which sit OUTSIDE
#                                  this subtree and stay `code`. The rest of
#                                  src/deploy/ is the runtime surface
#                                  (entrypoint.sh, hive.yaml, k8s manifests)
#                                  and stays `code`.
#
# A change to this script is itself a `.github/scripts/**` change: it appears
# in the changed-file list, matches no allowlist entry, and forces `code`, so
# a PR can never widen its own skip (same self-defending property the
# affected-package selection relies on).
#
# Never fails: every error path prints `code`.
set -uo pipefail

verdict=non-code
count=0
while IFS= read -r path || [ -n "$path" ]; do
  [ -n "$path" ] || continue
  count=$((count + 1))
  case "$path" in
    changelog.d/*|CHANGELOG.md|docs/*) ;;
    src/deploy/ci-runners/lke/*) ;;
    # src/ before the generic *.md: markdown under src/ is read by Go tests
    # (env-vars.md parity) and so must fall through to `code`.
    src/*) verdict=code ;;
    *.md) ;;
    *) verdict=code ;;
  esac
done

# An empty changed-file list is not a classification; fail closed toward
# running (mirrors affected-go-packages.sh's "empty changed-file list").
[ "$count" -gt 0 ] || verdict=code
echo "$verdict"
