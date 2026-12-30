# syntax=docker/dockerfile:1

# hivecommons/hive#7206 — bake the CI toolchain into the runner image.
#
# ── Why this exists ─────────────────────────────────────────────────────────
#
# Every `-race` shard needs a C toolchain (CGO_ENABLED=1), and the stock ARC
# runner image does not carry one. So each shard ran `apt-get install gcc
# libc6-dev` against the Ubuntu mirrors, which made a green test run depend on
# runner egress being healthy at that moment. It repeatedly was not:
# #6648 → #6870 → #6935 → #7124 → #7201, closed four times and back every time.
#
# Each previous fix softened the symptom rather than removing the dependency:
#
#   #6648  fail fast with one clear annotation  → still a failure, just sooner
#   #6870  bounded retry with backoff           → cannot conjure a route
#   #7009  offline .deb cache                   → the cache entry gets evicted
#   #7124  prune dead-branch caches             → 0 GB left to reclaim
#
# #7009 is sound, but it cannot win where it was placed. Measured 2026-09-16:
# the repo sits at 9.99 GB of its 10 GB Actions cache ceiling, buildkit blobs
# are 96.6% of that, and 6.57 GB of blobs were written in a single day. A
# few-tens-of-MB apt entry is always what LRU evicts, so race shards are
# permanently forced back onto the network.
#
# Baking the toolchain in takes it out of that competition entirely.
# `.github/scripts/ci-install-tool.sh` already no-ops when the tool is present:
#
#   1. If the tool is already present, do nothing. On GitHub-hosted runners gcc
#      and tmux are preinstalled, so the common path touches no network at all.
#
# So no workflow change is needed. The moment pods run this image, every race
# shard takes the zero-network path and the whole failure class goes away.
#
# ── Base image ──────────────────────────────────────────────────────────────
#
# Default matches the live runners: since 2026-12-25 they report
# `Current runner version: '2.339.1'` on a noble (Ubuntu 24.04) userspace,
# which is also what `apt-mirror-configmap.yaml` pins its suites to.
#
# The tag alone is not enough: it is mutable, so the registry can serve a
# different image under it than the one this pin was verified against
# (#28477). The `@sha256:` suffix pins the multi-arch index digest, the same
# way src/Dockerfile pins its golang and node bases. When bumping the runner
# version, resolve the NEW tag's digest (`docker buildx imagetools inspect
# <tag> --format '{{.Manifest.Digest}}'` prints it; plain
# `docker manifest inspect` does not) and update the tag and the digest
# together — the old digest never matches the new tag.
#
# Override if the deployment has moved on:
#   docker build --build-arg RUNNER_BASE_IMAGE=... -f src/deploy/ci-runners/Dockerfile .
#
# Keep this current with upstream actions/runner releases. Falling behind IS
# dangerous: GitHub rejects runner versions it has deprecated, and the runner
# scale set controller then tears the runner sets down until their spec
# changes. v2.337.0 was rejected on 2026-12-25 and no self-hosted job started
# for about three hours (#27017). `.github/workflows/ci-runner-version.yml`
# opens an issue when this pin falls behind; the README's "CI queue grows and
# no self-hosted job starts" runbook has the upgrade steps. Moving far enough
# that the Ubuntu RELEASE changes would also invalidate the `noble` suites
# written below, exactly as the README's #6648 caveat warns.
ARG RUNNER_BASE_IMAGE=summerwind/actions-runner:v2.339.1-ubuntu-24.04@sha256:2b6ab63cff4696415001c80be0aebf0f380bef07d1e04467f797eb2ea3789d51
FROM ${RUNNER_BASE_IMAGE}

ARG GITHUB_CLI_VERSION=2.108.0
ARG GITHUB_CLI_SHA256_AMD64=09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e
ARG GITHUB_CLI_SHA256_ARM64=46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02

# The base image runs as uid 1001 (`runner`), which does not own /etc/apt.
USER root

# Write the #6648 apt repair into the image BEFORE installing anything.
#
# The runner pods get this same configuration mounted from ConfigMap
# `hive-runner-apt-mirror`, but that only helps at RUN time, not BUILD time. If
# this image is built from inside the cluster — the obvious place to build it —
# the build itself hits the exact dead route #6648 is about: no IPv6 egress at
# all, and IPv4 to archive.ubuntu.com blocked. azure.archive.ubuntu.com carries
# the same archive, security suite included, and is reachable over IPv4.
#
# Built from outside the cluster this is harmless: azure.archive.ubuntu.com is
# a public mirror, so the build works in both places.
#
# These two files are kept byte-identical to the ConfigMap's copies, and
# TestCIRunnerDockerfileAptConfigMatchesConfigMap fails if they drift.
RUN set -eux; \
    printf '%s\n' \
      'Types: deb' \
      'URIs: http://azure.archive.ubuntu.com/ubuntu/' \
      'Suites: noble noble-updates noble-backports' \
      'Components: main universe restricted multiverse' \
      'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' \
      '' \
      'Types: deb' \
      'URIs: http://azure.archive.ubuntu.com/ubuntu/' \
      'Suites: noble-security' \
      'Components: main universe restricted multiverse' \
      'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' \
      > /etc/apt/sources.list.d/ubuntu.sources; \
    printf '%s\n' 'Acquire::ForceIPv4 "true";' \
      > /etc/apt/apt.conf.d/99-force-ipv4

# The toolchain itself.
#
#   gcc, libc6-dev  — cgo, required by every `go test -race` shard
#   tmux            — pkg/agent's hermetic terminal tests
#   gh              — issue/PR automation lanes that use the GitHub CLI
#
# The Ubuntu packages are precisely what ci-install-tool.sh is asked to install
# across .github/workflows/*, so this list is what makes every one of those call
# sites take the no-op path. GitHub CLI comes from the
# cli/cli GitHub release asset (per-arch tarball), pinned by ARG and checked
# against a per-arch SHA-256, the same way src/Dockerfile installs it. The
# cli.github.com apt repository is not used: it serves only the latest release,
# so an exact pin stopped resolving on every new release (#19129).
#
# Verification runs in the build, not just in the cluster: if a future base
# image drops one of these or the mirror goes stale, the build fails here
# rather than producing an image that silently sends CI back to the mirrors.
RUN set -eux; \
    apt-get update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      gcc \
      libc6-dev \
      make \
      python3-pip \
      python3-venv \
      rsync \
      shellcheck \
      tmux \
      zstd; \
    rm -rf /var/lib/apt/lists/*; \
    ARCH="$(dpkg --print-architecture)"; \
    case "$ARCH" in \
      amd64) GH_SHA256="${GITHUB_CLI_SHA256_AMD64}" ;; \
      arm64) GH_SHA256="${GITHUB_CLI_SHA256_ARM64}" ;; \
      *) echo "unsupported arch for gh: $ARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --retry 5 --retry-delay 5 --retry-all-errors \
      -o /tmp/gh.tar.gz "https://github.com/cli/cli/releases/download/v${GITHUB_CLI_VERSION}/gh_${GITHUB_CLI_VERSION}_linux_${ARCH}.tar.gz"; \
    echo "${GH_SHA256}  /tmp/gh.tar.gz" | sha256sum -c -; \
    tar xz --strip-components=2 -C /usr/local/bin -f /tmp/gh.tar.gz "gh_${GITHUB_CLI_VERSION}_linux_${ARCH}/bin/gh"; \
    chmod 0755 /usr/local/bin/gh; \
    rm -f /tmp/gh.tar.gz; \
    gcc --version; \
    tmux -V; \
    gh --version; \
    command -v gcc; \
    command -v tmux; \
    command -v make; \
    command -v shellcheck; \
    command -v zstd; \
    command -v rsync; \
    python3 -m ensurepip --version; \
    command -v gh

# Hot-CI phase 1: bake the per-shard setup into the image so jobs stop
# downloading it. Measured: "Install gotestsum" was the largest single prep step
# in the test shards, and the Go/Node tool-cache guards exist because
# setup-go/setup-node race on the shared node-local cache (#10234, #10518).
#
# All three are pinned by ARG and verified against a per-arch SHA-256. Workflows
# only use them when they match: .github/scripts/ci-baked-toolchain.sh accepts
# the baked Go only if it equals the version in src/go.mod and the baked Node
# only if it is major 22, and the gotestsum steps check for v1.13.0. Anything
# else falls back to the previous steps, so older images and go.mod bumps stay
# correct. Keep GO_VERSION in step with src/go.mod when rebuilding.
ARG GO_VERSION=1.26.12
ARG GO_SHA256_AMD64=625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f
ARG GO_SHA256_ARM64=f9d17b1a3568a74cf5ff519f43de64dd6b90460fb0fc875324b3df8aba991428
ARG NODE_VERSION=22.24.0
ARG NODE_SHA256_AMD64=041b90ba23e6cdf953295aa9eb437e4eba1e161eb492d52b63c1860ae428a463
ARG NODE_SHA256_ARM64=c43161714546e5d65752727747aa2cec49248b03429bc26d406a8c1b097cee85
ARG GOTESTSUM_VERSION=1.13.0
ARG GOTESTSUM_SHA256_AMD64=11ccddeaf708ef228889f9fe2f68291a75b27013ddfc3b18156e094f5f40e8ee
ARG GOTESTSUM_SHA256_ARM64=7644a4c5cd1bb978d56245aeab25a586ac5ac62adebed20a399548867c13499d
RUN set -eux; \
    ARCH="$(dpkg --print-architecture)"; \
    case "$ARCH" in \
      amd64) GO_SUM="${GO_SHA256_AMD64}"; NODE_SUM="${NODE_SHA256_AMD64}"; NODE_ARCH=x64; GTS_SUM="${GOTESTSUM_SHA256_AMD64}" ;; \
      arm64) GO_SUM="${GO_SHA256_ARM64}"; NODE_SUM="${NODE_SHA256_ARM64}"; NODE_ARCH=arm64; GTS_SUM="${GOTESTSUM_SHA256_ARM64}" ;; \
      *) echo "unsupported arch: $ARCH" >&2; exit 1 ;; \
    esac; \
    fetch() { curl -fsSL --retry 5 --retry-delay 5 --retry-all-errors -o "$2" "$1"; }; \
    fetch "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" /tmp/go.tgz; \
    echo "${GO_SUM}  /tmp/go.tgz" | sha256sum -c -; \
    tar -xz -C /usr/local -f /tmp/go.tgz; \
    fetch "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz" /tmp/node.tgz; \
    echo "${NODE_SUM}  /tmp/node.tgz" | sha256sum -c -; \
    tar -xz --strip-components=1 -C /usr/local -f /tmp/node.tgz \
      --exclude='*/CHANGELOG.md' --exclude='*/LICENSE' --exclude='*/README.md'; \
    fetch "https://github.com/gotestyourself/gotestsum/releases/download/v${GOTESTSUM_VERSION}/gotestsum_${GOTESTSUM_VERSION}_linux_${ARCH}.tar.gz" /tmp/gts.tgz; \
    echo "${GTS_SUM}  /tmp/gts.tgz" | sha256sum -c -; \
    tar -xz -C /usr/local/bin -f /tmp/gts.tgz gotestsum; \
    chmod 0755 /usr/local/bin/gotestsum; \
    rm -f /tmp/go.tgz /tmp/node.tgz /tmp/gts.tgz; \
    /usr/local/go/bin/go version; \
    node --version; \
    npm --version; \
    gotestsum --version
ENV PATH=/usr/local/go/bin:${PATH}
# semgrep and zizmor, pinned to the versions static-security.yml installs, in
# venvs the workflow reuses when the version matches (it falls back to a
# per-job pip install otherwise). Saves the ~1 min/PR pip install on the pool.
ARG SEMGREP_VERSION=1.183.0
ARG ZIZMOR_VERSION=1.31.1
RUN set -eux; \
    python3 -m venv /opt/semgrep; \
    /opt/semgrep/bin/pip install --quiet --no-cache-dir --disable-pip-version-check "semgrep==${SEMGREP_VERSION}"; \
    python3 -m venv /opt/zizmor; \
    /opt/zizmor/bin/pip install --quiet --no-cache-dir --disable-pip-version-check "zizmor==${ZIZMOR_VERSION}"; \
    /opt/semgrep/bin/semgrep --version --disable-version-check; \
    /opt/zizmor/bin/zizmor --version

# CA trust bundle refresh: distrust two Mozilla roots the root programs
# withdrew on 2026-10-17..20. Older Ubuntu 24.04 ca-certificates builds still
# ship the emSign entry while newer ones drop it (Comodo_AAA_Services_root is
# not shipped at all); each entry is rewritten only when present so a package
# refresh cannot break the build either way, and the final tests prove the
# roots are absent from the regenerated bundle. curl, git, gh and any Go built
# in a job read that bundle. Same recipe as src/Dockerfile; drop the block once
# every base image in use ships a package without the entries.
RUN set -eux; \
    for cert in mozilla/emSign_ECC_Root_CA_-_G3.crt mozilla/Comodo_AAA_Services_root.crt; do \
      if grep -q "^${cert}" /etc/ca-certificates.conf; then \
        sed -i -e "s|^${cert}|!&|" /etc/ca-certificates.conf; \
        grep -q "^!${cert}" /etc/ca-certificates.conf; \
      fi; \
    done; \
    update-ca-certificates --fresh; \
    ! test -e /etc/ssl/certs/emSign_ECC_Root_CA_-_G3.pem; \
    ! test -e /etc/ssl/certs/Comodo_AAA_Services_root.pem
# Node (actions/setup-node, JS actions) keeps its own Mozilla store; point it
# at the system store fixed above. NODE_EXTRA_CA_CERTS still layers on top.
ENV NODE_OPTIONS=--use-openssl-ca

# Back to the unprivileged runner user the base image expects. ARC's entrypoint
# and the runner binary both assume uid 1001; leaving this as root would change
# the security posture of every job.
USER runner
