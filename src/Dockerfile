# Base images are pulled from mirror.gcr.io (Google's quota-free Docker Hub
# pull-through cache of Docker Official Images) instead of Docker Hub or ECR
# Public: GitHub-hosted runners share egress IPs and exhaust Docker Hub's
# anonymous pull quota (429s, #11327), and ECR Public likewise meters anonymous
# pulls per shared-runner IP (429 "Data limit exceeded", #11757).
# The manifest-list digest is identical on the mirror, so the pins are unchanged.
# If the mirror itself throttles (429), CI probes it and rebuilds with
# `--build-arg BASE_REGISTRY=docker.io/library` (.github/actions/docker-base-registry);
# the digests are identical on both registries, so the pins are unchanged.
#
# Pinned to the golang:1.27-alpine multi-arch index digest to prevent
# floating-tag supply-chain risk. Refresh deliberately:
#   TOKEN=$(curl -s "https://auth.docker.io/token?service=registry.docker.io&scope=repository:library/golang:pull" | jq -r .token)
#   curl -sI -H "Authorization: Bearer $TOKEN" \
#     -H "Accept: application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json" \
#     https://registry-1.docker.io/v2/library/golang/manifests/1.27-alpine | grep -i docker-content-digest
# and update both the tag and the @sha256 digest together.
# No --platform: resolves to the target platform so the agent Go toolchain
# copied into the runtime image matches its arch (#11726). This stage must be
# declared BEFORE builder: every instruction after a FROM belongs to that
# stage, so placing it after builder's FROM hijacked the builder steps and
# left /hive, /bd, /hivectl unbuilt (v5 docker build broke on 470c2002).
ARG BASE_REGISTRY=mirror.gcr.io/library
FROM ${BASE_REGISTRY}/golang:1.27-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS agent-go

FROM --platform=$BUILDPLATFORM ${BASE_REGISTRY}/golang:1.27-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder
RUN apk add --no-cache git
WORKDIR /src

# Layer 1: cache Go module downloads (only re-runs when go.mod/go.sum change).
# The cache MOUNT (id=hive-go-mod) makes the always-re-executed download (see
# no-cache-filters in docker.yml) a no-op when the module cache is already
# populated. Mount contents never become image layers, so nothing here can
# ship a stale artifact — the mount is an input cache for `go`, which
# verifies modules against go.sum regardless of where they come from.
# src/go.work makes this a two-module workspace (root + the nested Crux
# module at src/crux, #13536): the root go.mod replaces the Crux module with
# ./crux, so its go.mod/go.sum must be present before `go mod download`.
COPY src/go.mod src/go.sum src/go.work src/go.work.sum ./
COPY src/crux/go.mod src/crux/go.sum ./crux/
RUN --mount=type=cache,id=hive-go-mod,target=/go/pkg/mod \
    for i in 1 2 3; do go mod download && break; [ "$i" = 3 ] && exit 1; sleep $((i * 2)); done

# Layer 2: copy source and build (re-runs on any source change)
COPY .git /repo/.git
COPY src/ .

ARG GIT_HASH=unknown
ARG GIT_BRANCH=unknown
# VERSION is the semver Hive reports (`hive --version`, heartbeats,
# registration), wired the same way as GIT_HASH/GIT_BRANCH: an -X ldflag that
# takes over from the Go linker default (cmd/hive/main.go, "0.0.0-dev") only
# when a value is resolved. If a caller passes VERSION explicitly it wins;
# otherwise the RUN below derives it from `git describe --tags --always`
# against the /repo/.git copied in above, so an ordinary docker.yml
# build self-stamps a real value ("4.34.0" on a release tag, "4.34.0-7-gSHA" a
# few commits ahead). This is what closes the gap where every image reported
# "0.0.0-dev": .github/workflows/tagged-release.yml deliberately does NOT
# rebuild — it retags the image docker.yml already published for that commit,
# so the version MUST be embedded at this original build. docker.yml therefore
# checks out with fetch-depth: 0 so the tag history git describe needs is
# present. See src/docs/releases.md, "The version constant".
ARG VERSION=""
ARG TARGETOS
ARG TARGETARCH
# Cache mounts for GOCACHE (/tmp/gobuild, matching the GOCACHE= below) and the
# module cache. docker.yml's `no-cache-filters: builder,runtime` still forces
# this RUN to re-execute on every build — that is the #3760 stale-binary
# defense and it stays — the mounts only make the re-executed compile
# INCREMENTAL. Correctness is `go`'s own: the build cache is keyed by content
# hash of every input, so a stale or corrupted cache entry can never produce a
# binary that differs from a cold build. The linker always writes /hive fresh.
RUN --mount=type=cache,id=hive-go-build,target=/tmp/gobuild \
    --mount=type=cache,id=hive-go-mod,target=/go/pkg/mod \
    GIT_HASH=$(git -C /repo rev-parse HEAD 2>/dev/null || echo "unknown") && \
    GIT_SHORT=$(if [ "$GIT_HASH" = "unknown" ]; then echo unknown; else printf '%s' "$GIT_HASH" | cut -c1-7; fi) && \
    if [ "$GIT_BRANCH" = "unknown" ] || [ -z "$GIT_BRANCH" ]; then GIT_BRANCH=$(git -C /repo rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown"); fi && \
    VERSION_LDFLAG="" && \
    RESOLVED_VERSION="$VERSION" && \
    if [ -z "$RESOLVED_VERSION" ]; then RESOLVED_VERSION=$(git -C /repo describe --tags --always 2>/dev/null || echo ""); fi && \
    if [ -n "$RESOLVED_VERSION" ]; then VERSION_LDFLAG="-X main.version=${RESOLVED_VERSION}"; fi && \
    BUILT_AT_LDFLAG="" && \
    BUILT_AT=$(git -C /repo log -1 --format=%ct 2>/dev/null || echo "") && \
    if [ -n "$BUILT_AT" ]; then BUILT_AT_LDFLAG="-X github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget.buildTimeStamp=${BUILT_AT}"; fi && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -ldflags "-X main.gitHash=${GIT_HASH} -X main.gitShort=${GIT_SHORT} -X main.gitBranch=${GIT_BRANCH} ${VERSION_LDFLAG} ${BUILT_AT_LDFLAG}" -o /hive ./cmd/hive && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /bd ./cmd/bd && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /hive-backup ./cmd/hive-backup && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -ldflags "-X github.com/hivecommons/hive/pkg/hivectl.buildVersion=${RESOLVED_VERSION} -X github.com/hivecommons/hive/pkg/hivectl.buildCommit=${GIT_HASH}" -o /hivectl ./cmd/hivectl && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -ldflags "-X main.gitHash=${GIT_HASH} -X main.gitShort=${GIT_SHORT} -X main.gitBranch=${GIT_BRANCH} ${VERSION_LDFLAG}" -o /hive-admin-mcp ./cmd/hive-admin-mcp && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /crux ./cmd/crux && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /hive-whisper ./cmd/hive-whisper && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /hive-pdftext ./cmd/hive-pdftext && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /hive-bob-guard ./cmd/hive-bob-guard && \
    GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 go build -o /hive-doctor-file ./cmd/hive-doctor-file


# --- Go security scanners for the sec-check lane (#18192) ---
# The sec-check policy runs govulncheck and gosec on Go targets; until this
# stage existed the policy named scanners the image never shipped. Pins match
# .github/workflows/go-security-analysis.yml so an agent in the pod and CI
# reach the same verdict on the same tree — bump both places together. The
# gosec floor is load-bearing (see that workflow): v2.21.4 pins a
# golang.org/x/tools that does not compile under current Go.
#
# Cross-compiled on BUILDPLATFORM like /hive above so the arm64 image does not
# compile two tool trees under QEMU. Only the two static binaries leave this
# stage: the module and build caches are mounts, never image layers.
# `go install pkg@version` writes to $GOPATH/bin/${GOOS}_${GOARCH}/ when
# cross-compiling and to $GOPATH/bin/ when the target equals the host, and it
# refuses GOBIN for cross builds, so the copy below checks both locations.
FROM --platform=$BUILDPLATFORM ${BASE_REGISTRY}/golang:1.27-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS go-sec-tools
ARG GOVULNCHECK_VERSION=1.11.0
ARG GOSEC_VERSION=2.29.0
ARG TARGETOS
ARG TARGETARCH
# One `go install` per tool: with pkg@version arguments go requires every
# argument to come from the same module at the same version.
RUN --mount=type=cache,id=hive-go-build,target=/tmp/gobuild \
    --mount=type=cache,id=hive-go-mod,target=/go/pkg/mod \
    for pkg in "golang.org/x/vuln/cmd/govulncheck@v${GOVULNCHECK_VERSION}" \
               "github.com/securego/gosec/v2/cmd/gosec@v${GOSEC_VERSION}"; do \
      for i in 1 2 3; do \
        GOCACHE=/tmp/gobuild GOOS=${TARGETOS} GOARCH=${TARGETARCH} CGO_ENABLED=0 \
          go install "$pkg" && break; \
        [ "$i" = 3 ] && exit 1; sleep $((i * 2)); \
      done; \
    done && \
    mkdir -p /out && \
    for b in govulncheck gosec; do \
      if [ -x "/go/bin/${TARGETOS}_${TARGETARCH}/$b" ]; then cp "/go/bin/${TARGETOS}_${TARGETARCH}/$b" "/out/$b"; \
      else cp "/go/bin/$b" "/out/$b"; fi; \
    done


# --- tmux from source (cached until TMUX_VERSION changes) ---
# Pinned to the node:26-slim multi-arch index digest to prevent floating-tag
# supply-chain risk. Refresh deliberately (same technique as golang above,
# repo library/node, tag 26-slim) and update both the tag and the @sha256
# digest together in BOTH FROM node:26-slim lines in this file.
FROM ${BASE_REGISTRY}/node:26-slim@sha256:733cc443cf6497f7bbaa3e522c0367f36a806b53713eae68cbc28bfbc5e8849b AS tmux-builder
ARG TARGETARCH
ARG TMUX_VERSION=3.5a
ARG TMUX_SHA256_AMD64=16216bd0877170dfcc64157085ba9013610b12b082548c7c9542cc0103198951
ARG TMUX_SHA256_ARM64=16216bd0877170dfcc64157085ba9013610b12b082548c7c9542cc0103198951
RUN apt-get update && apt-get install -y --no-install-recommends \
    curl gcc make pkg-config libevent-dev libncurses-dev bison ca-certificates \
 && ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" \
 && case "$ARCH" in \
      amd64) TMUX_SHA256="$TMUX_SHA256_AMD64" ;; \
      arm64) TMUX_SHA256="$TMUX_SHA256_ARM64" ;; \
      *) echo "unsupported arch for tmux: $ARCH" >&2; exit 1 ;; \
    esac \
 && curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /tmp/tmux.tar.gz "https://github.com/tmux/tmux/releases/download/${TMUX_VERSION}/tmux-${TMUX_VERSION}.tar.gz" \
 && echo "${TMUX_SHA256}  /tmp/tmux.tar.gz" | sha256sum -c - \
 && tar xz -C /tmp -f /tmp/tmux.tar.gz \
 && cd /tmp/tmux-${TMUX_VERSION} && ./configure --prefix=/usr/local && make -j$(nproc) && make install \
 && rm -rf /tmp/tmux-${TMUX_VERSION} /tmp/tmux.tar.gz

# --- crux-tmux: agent sessions on libghostty instead of tmux (optional) ---
# Off by default: without CRUX_TMUX_REF these layers do nothing and the image
# has no crux-tmux. With it, crux-tmux is built from that hivecommons/crux
# commit or tag, and CRUX_SESSION_BACKEND=libghostty at run time selects it
# (src/docs/env-vars.md). The native library takes about ten minutes.
# Versions and checksums are the ones in hivecommons/crux ci.yml (libghostty
# job); refresh them together. The base digests are the ones used above.
FROM ${BASE_REGISTRY}/golang:1.27-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS crux-tmux-go
FROM ${BASE_REGISTRY}/node:26-slim@sha256:733cc443cf6497f7bbaa3e522c0367f36a806b53713eae68cbc28bfbc5e8849b AS crux-tmux-builder
ARG TARGETARCH
ARG CRUX_TMUX_REF=""
ARG CRUX_TMUX_REPO=https://github.com/hivecommons/crux
ARG ZIG_VERSION=0.17.1
ARG ZIG_SHA256_AMD64=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a
ARG ZIG_SHA256_ARM64=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795
ARG LGVT_VERSION=1.1.0
ARG LGVT_SHA256=e6bc7f1299b57c74c61fbf8d8a05cc102974d0a848731dae568bb7a362eee570
ARG LGVT_DEPS_SHA256=a4165a3ad16193a0740eb77d1b1379d43cfd90f42d42a89bf74ce21794eb5ac8
COPY --from=crux-tmux-go /usr/local/go /usr/local/go
RUN mkdir -p /out; [ -n "$CRUX_TMUX_REF" ] || exit 0; set -eu; \
    apt-get update; apt-get install -y --no-install-recommends curl ca-certificates git gcc libc6-dev pkg-config xz-utils; \
    case "${TARGETARCH:-$(dpkg --print-architecture)}" in \
      amd64) ZIG=zig-x86_64-linux-$ZIG_VERSION; ZIG_SHA256=$ZIG_SHA256_AMD64 ;; \
      arm64) ZIG=zig-aarch64-linux-$ZIG_VERSION; ZIG_SHA256=$ZIG_SHA256_ARM64 ;; \
      *) echo "unsupported arch for crux-tmux: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    mkdir /tmp/lgvt; cd /tmp/lgvt; \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o zig.tar.xz "https://ziglang.org/download/$ZIG_VERSION/$ZIG.tar.xz"; \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o vt.tar.gz "https://release.files.ghostty.org/libghostty-vt/$LGVT_VERSION/libghostty-vt-$LGVT_VERSION.tar.gz"; \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o deps.tar.gz "https://release.files.ghostty.org/libghostty-vt/$LGVT_VERSION/libghostty-vt-$LGVT_VERSION-deps.tar.gz"; \
    printf '%s  %s\n' "$ZIG_SHA256" zig.tar.xz "$LGVT_SHA256" vt.tar.gz "$LGVT_DEPS_SHA256" deps.tar.gz | sha256sum -c -; \
    tar xJf zig.tar.xz; tar xzf vt.tar.gz; tar xzf deps.tar.gz; mkdir zig-cache; \
    cd "libghostty-vt-$LGVT_VERSION"; \
    ZIG_GLOBAL_CACHE_DIR=/tmp/lgvt/zig-cache "/tmp/lgvt/$ZIG/zig" build --prefix /opt/libghostty-vt \
      --system "/tmp/lgvt/libghostty-vt-$LGVT_VERSION-deps" -Doptimize=ReleaseFast -Dcpu=baseline; \
    cd /; rm -rf /tmp/lgvt
RUN [ -n "$CRUX_TMUX_REF" ] || exit 0; set -eu; \
    git init -q /tmp/crux; cd /tmp/crux; \
    git fetch -q --depth 1 "$CRUX_TMUX_REPO" "$CRUX_TMUX_REF"; git checkout -q FETCH_HEAD; \
    PKG_CONFIG_PATH=/opt/libghostty-vt/lib/pkgconfig GOTOOLCHAIN=local CGO_ENABLED=1 \
      /usr/local/go/bin/go build -tags libghostty -o /out/crux-tmux ./cmd/crux-tmux; \
    /out/crux-tmux -V

# --- Built-in Inbox transcription engine (src/docs/inbox-transcription.md) ---
# whisper.cpp (MIT) for speech-to-text and a minimal LGPL FFmpeg for decoding
# recordings (mp3, m4a/mp4 AAC, webm/ogg Opus and Vorbis, FLAC, WAV) to the
# 16 kHz mono WAV whisper needs. Both run only inside the hive-whisper sandbox
# (src/cmd/hive-whisper): a separate low-privilege uid, no environment, CPU,
# memory and wall-clock limits, a private 0700 work dir. No model ships in the
# image; the hive downloads a pinned, checksummed ggml model on first use (or
# the operator pre-seeds /data/models/whisper).
#
# FFmpeg is configured with --disable-everything and only the audio demuxers,
# decoders, the WAV muxer and file/pipe protocols enabled: no network
# protocols, no autodetected external libraries and no --enable-gpl or
# --enable-nonfree, so the binary is LGPL-2.1-or-later (asserted below).
#
# whisper.cpp is built with every CPU variant of the ggml backend
# (GGML_CPU_ALL_VARIANTS, loaded at run time), so one image picks AVX2/AVX-512
# on amd64 and dotprod/fp16/SVE on arm64 without risking SIGILL on older
# cores. No OpenMP (ggml's own thread pool), no curl, no SDL.
#
# Compiled for the TARGET platform like tmux above (arm64 builds on the native
# ARM runner). Pinned to the same node:26-slim digest; refresh together.
FROM ${BASE_REGISTRY}/node:26-slim@sha256:733cc443cf6497f7bbaa3e522c0367f36a806b53713eae68cbc28bfbc5e8849b AS whisper-builder
ARG WHISPER_CPP_VERSION=1.9.5
ARG WHISPER_CPP_SHA256=ff1a9053feb509ff9d7729703355541ae9690073a6b1c40eb692c962e0dc1720
ARG FFMPEG_VERSION=8.1.3
ARG FFMPEG_SHA256=7138d28c96d9d3e3af4ee3d8cad72741f8ffb40da90c1112235dea3ecd3178a3
RUN apt-get update && apt-get install -y --no-install-recommends \
    curl ca-certificates gcc g++ make cmake xz-utils pkg-config \
 && rm -rf /var/lib/apt/lists/*
RUN curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /tmp/ffmpeg.tar.xz "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz" \
 && echo "${FFMPEG_SHA256}  /tmp/ffmpeg.tar.xz" | sha256sum -c - \
 && mkdir -p /tmp/ffmpeg && tar xJ -C /tmp/ffmpeg --strip-components=1 -f /tmp/ffmpeg.tar.xz \
 && cd /tmp/ffmpeg \
 && ./configure --prefix=/opt/hive-whisper --disable-everything --disable-autodetect --disable-network \
      --disable-doc --disable-debug --disable-ffplay --disable-ffprobe --disable-x86asm \
      --enable-static --disable-shared --enable-small \
      --enable-ffmpeg --enable-avcodec --enable-avformat --enable-avfilter --enable-swresample \
      --enable-protocol=file,pipe \
      --enable-demuxer=mov,matroska,ogg,mp3,wav,flac,aac \
      --enable-parser=aac,mpegaudio,opus,vorbis,flac \
      --enable-decoder=aac,aac_latm,alac,mp3,mp3float,opus,vorbis,flac,pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_u8,pcm_alaw,pcm_mulaw \
      --enable-encoder=pcm_s16le --enable-muxer=wav \
      --enable-filter=aresample,aformat,anull \
 && make -j"$(nproc)" && make install \
 && /opt/hive-whisper/bin/ffmpeg -hide_banner -L | grep -q "Lesser General Public" \
 && ! /opt/hive-whisper/bin/ffmpeg -hide_banner -buildconf | grep -Eq -- "--enable-(gpl|nonfree)" \
 && rm -rf /opt/hive-whisper/include /opt/hive-whisper/lib /opt/hive-whisper/share /tmp/ffmpeg /tmp/ffmpeg.tar.xz
RUN curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /tmp/whisper.tar.gz "https://github.com/ggml-org/whisper.cpp/archive/refs/tags/v${WHISPER_CPP_VERSION}.tar.gz" \
 && echo "${WHISPER_CPP_SHA256}  /tmp/whisper.tar.gz" | sha256sum -c - \
 && mkdir -p /tmp/whisper && tar xz -C /tmp/whisper --strip-components=1 -f /tmp/whisper.tar.gz \
 && cmake -S /tmp/whisper -B /tmp/whisper/build -DCMAKE_BUILD_TYPE=Release \
      -DCMAKE_INSTALL_PREFIX=/opt/hive-whisper -DCMAKE_INSTALL_RPATH=/opt/hive-whisper/lib \
      -DBUILD_SHARED_LIBS=ON -DGGML_NATIVE=OFF -DGGML_BACKEND_DL=ON -DGGML_CPU_ALL_VARIANTS=ON \
      -DGGML_BACKEND_DIR=/opt/hive-whisper/lib -DGGML_OPENMP=OFF \
      -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_EXAMPLES=ON -DWHISPER_CURL=OFF -DWHISPER_SDL2=OFF \
 && cmake --build /tmp/whisper/build -j"$(nproc)" --target whisper-cli \
 && cmake --build /tmp/whisper/build -j"$(nproc)" \
 && cmake --install /tmp/whisper/build \
 && find /opt/hive-whisper/bin -type f ! -name whisper-cli ! -name ffmpeg -delete \
 && rm -rf /opt/hive-whisper/include /opt/hive-whisper/lib/cmake /opt/hive-whisper/lib/pkgconfig /tmp/whisper /tmp/whisper.tar.gz \
 && /opt/hive-whisper/bin/whisper-cli --help >/dev/null 2>&1 \
 && ls /opt/hive-whisper/lib/ | grep -q "ggml-cpu" \
 && du -sh /opt/hive-whisper

# Pinned to the same node:26-slim digest as the tmux-builder stage above —
# refresh both FROM lines together.
#
# The final stage is NAMED `runtime` so the CI build steps can list it in
# `no-cache-filters` alongside `builder`. Busting ONLY `builder` rebuilt a fresh
# /hive but let BuildKit serve the final-stage `COPY --from=builder /hive` layer
# (and the rewrite RUN below) from the branch-scoped GHA cache — so a fresh
# binary was rebuilt and then discarded, and the OLD binary shipped. See the
# stale-binary note in .github/workflows/docker.yml.
FROM ${BASE_REGISTRY}/node:26-slim@sha256:733cc443cf6497f7bbaa3e522c0367f36a806b53713eae68cbc28bfbc5e8849b AS runtime

# --- Layer 1: system packages (rarely changes) ---
# util-linux provides `setpriv`, used by the entrypoint to drop to `dev` with an
# AMBIENT CAP_NET_ADMIN (bounding-set gated) so the proxy's SO_MARK egress-gate
# works without a file capability on the binary (#3760). gosu is the fallback
# when setpriv is unavailable or the bounding set lacks NET_ADMIN.
RUN apt-get update && apt-get install -y --no-install-recommends \
    git ca-certificates bash curl bzip2 gosu util-linux iptables inotify-tools libevent-core-2.1-7 \
    procps gcc libc6-dev \
 && rm -rf /var/lib/apt/lists/*

# --- Layer 1b: CA trust bundle refresh ---
# Distrust two Mozilla roots that the browser/OS root programs withdrew trust
# from on 2026-10-17..20. Debian's ca-certificates 20250419+deb13u1 already
# drops the entries while older package builds still ship them; each entry is
# rewritten only when present so a package refresh cannot break the build
# either way. Static-bundle clients — curl, git, Python
# (Debian's certifi points at the system bundle), Go via the system store and
# the entrypoint's SSL_CERT_FILE combined bundle (built FROM this file), and
# codex (OpenSSL system store) — all read /etc/ssl/certs/ca-certificates.crt,
# so one regeneration here covers them. The `!` prefix is Debian's documented
# way to keep a cert out of the bundle; the final tests prove the roots are
# absent from the regenerated bundle whichever package build is installed.
# Drop the block once every base image in use ships a package without them.
RUN for cert in mozilla/emSign_ECC_Root_CA_-_G3.crt mozilla/Comodo_AAA_Services_root.crt; do \
      if grep -q "^${cert}" /etc/ca-certificates.conf; then \
        sed -i -e "s|^${cert}|!&|" /etc/ca-certificates.conf \
        && grep -q "^!${cert}" /etc/ca-certificates.conf || exit 1; \
      fi; \
    done \
 && update-ca-certificates --fresh \
 && ! test -e /etc/ssl/certs/emSign_ECC_Root_CA_-_G3.pem \
 && ! test -e /etc/ssl/certs/Comodo_AAA_Services_root.pem
# Node ships its own copy of the Mozilla store and ignores the system bundle
# (NODE_EXTRA_CA_CERTS can only ADD roots). --use-openssl-ca makes Node — and
# the Copilot CLI, a Node SEA that honours NODE_OPTIONS — verify against the
# OpenSSL store regenerated above instead; NODE_EXTRA_CA_CERTS (the proxy CA
# set by the entrypoint / agent manager) still layers on top of it. Agents
# inherit this through os.Environ(). Claude Code is a Bun binary and does not
# read NODE_OPTIONS, but it already rejects these chains with its own store.
ENV NODE_OPTIONS=--use-openssl-ca

COPY --from=tmux-builder /usr/local/bin/tmux /usr/local/bin/tmux
# Empty unless the image was built with CRUX_TMUX_REF.
COPY --from=crux-tmux-builder /out/ /usr/local/bin/

# su-exec: lightweight setuid exec for UID switching from non-root.
# gosu rejects SUID mode, so we use su-exec (which is designed for it)
# for the manager's dev→agent UID switches (crux/agent/manager.go,
# pkg/dashboard/workspace_cleanup.go, deploy/ttyd-tmux.sh — all invoked by the
# non-root `dev` process AFTER the entrypoint's `exec gosu dev`, so a SUID
# helper or CAP_SETUID is genuinely required to switch to agent UIDs at runtime).
#
# SECURITY (C6, CWE-250/269). Two hardening measures over the old
# `curl master | gcc | chmod u+s` (which produced a world-executable
# setuid-root binary, mode 4755, that ANY agent UID could run as
# `su-exec root sh` → root in the pod holding the org App key + all agent
# tokens + iptables control):
#
#  1. SUPPLY CHAIN: pin su-exec.c by COMMIT SHA (not the moving `master` ref)
#     and verify its SHA256 before compiling. An upstream force-push or a
#     MITM'd raw.githubusercontent.com can no longer swap the source under us.
#
#  2. PRIVILEGE ISOLATION: the binary is owned root:hive-launch mode 4750, NOT
#     world-exec 4755. Only root and members of the `hive-launch` group may
#     exec it. The sole member of hive-launch is `dev` (UID 1001), the process
#     that legitimately launches agents. Agent UIDs (2001+) are in group `node`
#     — NOT hive-launch — so an agent trying `su-exec root sh` now gets EACCES
#     at exec, restoring the per-UID isolation the world-exec bit collapsed.
#     Note: root:node 4750 would NOT be enough — `dev` AND every agent share
#     group node, so a node-group SUID is still agent-executable. A dedicated
#     launcher group is what actually excludes the agents.
#
# Full removal of SUID (make dev switch UIDs via CAP_SETUID/CAP_SETGID instead)
# was considered and rejected — see PR body: it needs ambient/inheritable caps
# that fight `allowPrivilegeEscalation: false`, and the hub's netadmin_reconcile
# JSON-Patches the whole securityContext to `{NET_ADMIN}` on drift, silently
# wiping any SETUID/SETGID grant on live hives.
ARG SU_EXEC_COMMIT=89c016e6e08749d583efdeda04b9f73e1218e253
ARG SU_EXEC_SHA256=0c90fe15804f2670037b90e72eb496579fe00d2c15765e5fe2ddec0f5afa35fa
RUN curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /tmp/su-exec.c "https://raw.githubusercontent.com/ncopa/su-exec/${SU_EXEC_COMMIT}/su-exec.c" \
 && echo "${SU_EXEC_SHA256}  /tmp/su-exec.c" | sha256sum -c - \
 && gcc -Wall -o /usr/local/bin/su-exec /tmp/su-exec.c \
 && rm /tmp/su-exec.c \
 && apt-get purge -y gcc libc6-dev && apt-get autoremove -y

# Non-root user for agent processes (Claude Code refuses --dangerously-skip-permissions as root)
# node:24-slim already has group 1000 (node), so reuse it as dev's primary group.
# `hive-launch` is a dedicated supplementary group whose ONLY member is dev; it
# gates exec of the SUID su-exec helper (chmod 4750 below) so agent UIDs — which
# are in group node but NOT hive-launch — cannot run it. See the su-exec C6 note.
#
# The GID is PINNED (not left to groupadd --system's dynamic allocation) because
# Kubernetes `fsGroup` and Secret `defaultMode: 0440` are what keep the projected
# GitHub App PEMs readable by dev while excluding agent UIDs (audit N5, CWE-732).
# fsGroup takes a numeric GID — it cannot name a group — so this value is part of
# the deployment contract and must stay in sync with src/deploy/k8s/*.yaml and the
# SaaS provisioning template in src/pkg/hub/saas_provision.go.
ARG HIVE_LAUNCH_GID=1002
RUN if getent group "${HIVE_LAUNCH_GID}" >/dev/null; then \
      echo "FATAL: GID ${HIVE_LAUNCH_GID} is already taken by '$(getent group "${HIVE_LAUNCH_GID}" | cut -d: -f1)'." >&2; \
      echo "       fsGroup in the deployment manifests pins this GID; pick a free one and update" >&2; \
      echo "       src/deploy/k8s/*.yaml and saas_provision.go together." >&2; \
      exit 1; \
    fi \
 && groupadd --system --gid "${HIVE_LAUNCH_GID}" hive-launch \
 && useradd -m -u 1001 -g node -G hive-launch -s /bin/bash dev \
 && chown root:hive-launch /usr/local/bin/su-exec \
 && chmod 4750 /usr/local/bin/su-exec \
 && [ "$(stat -c '%G' /usr/local/bin/su-exec)" = "hive-launch" ]

# --- Layer 2: ttyd (pinned version for reproducible builds) ---
ARG TTYD_VERSION=1.7.7
ARG TTYD_SHA256_AMD64=8a217c968aba172e0dbf3f34447218dc015bc4d5e59bf51db2f2cd12b7be4f55
ARG TTYD_SHA256_ARM64=b38acadd89d1d396a0f5649aa52c539edbad07f4bc7348b27b4f4b7219dd4165
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) TTYD_ARCH=x86_64; TTYD_SHA256="$TTYD_SHA256_AMD64" ;; \
      arm64) TTYD_ARCH=aarch64; TTYD_SHA256="$TTYD_SHA256_ARM64" ;; \
      *) echo "unsupported arch for ttyd: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /usr/local/bin/ttyd \
      "https://github.com/tsl0922/ttyd/releases/download/${TTYD_VERSION}/ttyd.${TTYD_ARCH}" && \
    echo "${TTYD_SHA256}  /usr/local/bin/ttyd" | sha256sum -c - && \
    chmod +x /usr/local/bin/ttyd

# --- Layer 2b: GitHub CLI (off-PATH — only snapshot publisher uses it) ---
ARG GH_VERSION=2.108.0
ARG GH_SHA256_AMD64=09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e
ARG GH_SHA256_ARM64=46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) GH_ARCH=amd64; GH_SHA256="$GH_SHA256_AMD64" ;; \
      arm64) GH_ARCH=arm64; GH_SHA256="$GH_SHA256_ARM64" ;; \
      *) echo "unsupported arch for gh: $ARCH" >&2; exit 1 ;; \
    esac && \
    mkdir -p /opt/hive/bin && \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors -o /tmp/gh.tar.gz "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${GH_ARCH}.tar.gz" && \
    echo "${GH_SHA256}  /tmp/gh.tar.gz" | sha256sum -c - && \
    tar xz --strip-components=2 -C /opt/hive/bin -f /tmp/gh.tar.gz "gh_${GH_VERSION}_linux_${GH_ARCH}/bin/gh" && \
    mv /opt/hive/bin/gh /opt/hive/bin/gh-real && \
    chmod +x /opt/hive/bin/gh-real && \
    rm -f /tmp/gh.tar.gz

# --- Layer 3: GitHub Copilot CLI (frequent updates) ---
# Pinned for MITM-proxy compatibility. History: 1.0.6x went native-only with
# a rustls/webpki-roots TLS stack that rejected the proxy's forged certs, so
# the hive sat on 1.0.59 (last version whose Node.js fallback honored
# NODE_EXTRA_CA_CERTS) with the native binary deleted. As of 1.0.78 the
# platform package is a Node SEA again with an explicit NODE_EXTRA_CA_CERTS
# handler (plus SSL_CERT_FILE/SSL_CERT_DIR), so the proxy CA is trusted
# without any binary surgery. Do NOT re-add the old rm-the-binary hack: the
# 1.0.78 npm wrapper only spawns the platform binary — deleting it now
# breaks the CLI outright instead of triggering a fallback.
ARG COPILOT_VERSION=1.0.129
# NOTE (#7365): --ignore-scripts is safe here and needs NO vendor follow-up
# step, unlike Layer 7 (claude-code). The two packages link their platform
# binary by different mechanisms:
#   - @anthropic-ai/claude-code has `postinstall: node install.cjs`, which is
#     what --ignore-scripts skips — hence Layer 7 runs it explicitly.
#   - @github/copilot declares NO scripts at all (`npm view @github/copilot
#     scripts` is empty). Its platform binary is a plain optionalDependency,
#     which npm installs regardless of --ignore-scripts, and npm-loader.js
#     resolves at runtime via import.meta.resolve from its OWN directory.
# Verified by installing 1.0.78 with --ignore-scripts into a scratch prefix:
# @github/copilot/node_modules/@github/copilot-<platform> is present. It is
# NESTED, not hoisted, which is why `ls /usr/local/lib/node_modules/@github`
# does not show it and #7365 first read as a missing package. Do not "fix"
# this layer by adding a platform-package install; the gap was in
# bin/copilot-models.mjs, which never told the SDK where the CLI was.
COPY src/deploy/image-npm-tool.cjs /usr/local/share/hive/image-npm-tool.cjs
# Layer budget (#29449): every RUN/COPY here is one image layer, and a Docker
# daemon with the classic image store refuses to LOAD an image whose layer
# chain exceeds 127 ("max depth exceeded" — the arm64 freshness guard's local
# --load rebuild fails). node:26-slim contributes 4 base layers, so the runtime
# stage must stay well under 123. The lockfile version checks therefore run
# INSIDE the install RUN they guard (check first, then the install it pins)
# instead of as their own layers; test_dockerfile_npm_pins.py still requires
# each npm ci to be led by its check, and a failed check still fails the build
# (only the install itself keeps its WARN fallback).
COPY src/deploy/copilot/package.json src/deploy/copilot/package-lock.json /opt/hive/npm/copilot/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/copilot COPILOT_VERSION && \
    { npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/copilot \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/copilot "$(npm root -g)" && npm cache clean --force || \
      echo "WARN: GitHub Copilot CLI install failed — skipping"; }
# Wrap the platform binary so it starts through glibc's ld.so (#17729): the
# Bun single-file ET_EXEC the package ships is rejected with ENOEXEC by Linux
# 6.12 binfmt_elf (OKE UEK8 upgrade took every copilot agent down), while the
# dynamic loader maps the same file fine. The installer is idempotent and a
# no-op when the copilot layer above was skipped.
COPY bin/install-copilot-exec-shim.sh /usr/local/bin/install-copilot-exec-shim.sh
RUN chmod +x /usr/local/bin/install-copilot-exec-shim.sh && \
    /usr/local/bin/install-copilot-exec-shim.sh /usr/local/lib/node_modules

# --- Layer 3b: GitHub Copilot SDKs (pinned; powers SDK-based model discovery) ---
# The dashboard's copilot model discovery prefers a probe through the official
# SDK (bin/copilot-models.mjs → /usr/local/bin/copilot-models.mjs) because it
# rides the CLI's own auth and TLS handling. The helper pins the SDK's runtime
# connection to the Layer 3 CLI entry above, so the newer @github/copilot the
# SDK nests as its own dependency is never executed (its native binary would
# reject the proxy CA). Tolerant of failure like the copilot layer: discovery
# falls back to the raw HTTP probe when no SDK is present.
#
# BOTH SDK generations are installed on purpose (#21106). The CLI and the SDK
# negotiate a JSON-RPC protocol version, and the two pins move independently:
#   - @github/copilot-sdk (LEGACY, deprecated) speaks protocol 3-3;
#   - @microsoft/copilot-sdk (successor) speaks protocol 4-4.
# The CLI moved from protocol 3 (1.0.88, this layer's pin) to protocol 4
# (1.0.118, the v6 pin) in between. An image carrying only the legacy SDK and
# a protocol-4 CLI fails every probe with "SDK supports versions 3-3, but
# server reports version 4", degrades to the HTTP catalog, and self-reports
# model_discovery_degraded. bin/copilot-models.mjs loads whichever installed
# SDK can negotiate with the CLI, so this layer does not have to stay in
# lockstep with Layer 3's CLI pin — and a future CLI bump cannot silently
# break discovery the way #21045 did.
#
# Bound each optional install so a stalled registry download cannot consume
# the overlayfs exec guard's entire job timeout before it runs its assertion.
# -k escalates to SIGKILL: npm can ignore SIGTERM while a fetch hangs (one
# run sat 945s past the 120s SIGTERM), so a bare timeout is no bound at all.
ARG COPILOT_SDK_VERSION=1.0.8
ARG COPILOT_SDK_V2_VERSION=2.0.6
COPY src/deploy/copilot-sdk/package.json src/deploy/copilot-sdk/package-lock.json /opt/hive/npm/copilot-sdk/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/copilot-sdk COPILOT_SDK_VERSION && \
    { timeout -k 15s 120s npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/copilot-sdk \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/copilot-sdk "$(npm root -g)" && npm cache clean --force || \
      echo "WARN: legacy GitHub Copilot SDK install failed — skipping"; }
COPY src/deploy/copilot-sdk-v2/package.json src/deploy/copilot-sdk-v2/package-lock.json /opt/hive/npm/copilot-sdk-v2/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/copilot-sdk-v2 COPILOT_SDK_V2_VERSION && \
    { timeout -k 15s 180s npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/copilot-sdk-v2 \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/copilot-sdk-v2 "$(npm root -g)" && npm cache clean --force || \
      echo "WARN: Microsoft Copilot SDK install failed — skipping"; }

# --- Layer 4: OpenAI Codex CLI (pinned; backend: codex + live model discovery) ---
# Pinned for reproducibility; version matches src/Dockerfile.contributor —
# keep the two pins in sync. @openai/codex resolves a platform-specific
# native binary (@openai/codex-<platform>) via optionalDependencies, so a
# plain npm install serves both linux/amd64 and linux/arm64.
# Tolerant of failure like the copilot layer: if codex is absent, the
# dashboard's codex model discovery (`codex app-server` model/list — pure
# local stdio, no network, unaffected by the proxy CA) falls back to the
# static list, and non-codex backends are unaffected.
ARG CODEX_VERSION=0.180.0
ARG CLINE_VERSION=3.0.77
# --- Layer 5: Cline CLI (pinned WITH a committed lockfile; #24912) ---
# `npm install cline@X` re-resolves cline's whole dependency tree on every
# build, so a fresh publish of any transitive dependency (ai@7.1.12 and
# ai@7.1.13 on 2026-12-17) can make npm advertise a version before every
# registry replica serves its tarball — an ETARGET/404 that outlasted the
# #16667 retry window twice and reddened unrelated PRs. Install from the
# committed lockfile (src/deploy/cline/package-lock.json) instead: `npm ci`
# resolves nothing, so a new publish of any dependency can neither change
# nor break the build. Bumping cline is now an explicit lockfile + ARG
# change, like the other CLI pins; the drift check below fails the build if
# the two are bumped apart. The #16667 retry loop stays for transient
# tarball-fetch failures. Keep in sync with src/Dockerfile.contributor.
COPY src/deploy/cline/package.json src/deploy/cline/package-lock.json /opt/hive/cline/
RUN node -e 'const lock=require("/opt/hive/cline/package-lock.json"); const pinned=lock.packages["node_modules/cline"].version; if(pinned!==process.env.CLINE_VERSION){console.error("src/deploy/cline lockfile pins cline@"+pinned+" but CLINE_VERSION="+process.env.CLINE_VERSION+" - bump them together"); process.exit(1)}'
RUN attempt=1; \
    until npm ci --ignore-scripts --no-fund --no-audit --prefix /opt/hive/cline; do \
      status=$?; \
      if [ "$attempt" -ge 4 ]; then exit "$status"; fi; \
      echo "Cline install failed (attempt $attempt/4); retrying in 60s" >&2; \
      sleep 60; \
      attempt=$((attempt + 1)); \
    done \
    && ln -sf /opt/hive/cline/node_modules/cline/bin/cline /usr/local/bin/cline \
    && cline --version
COPY src/deploy/codex/package.json src/deploy/codex/package-lock.json /opt/hive/npm/codex/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/codex CODEX_VERSION && \
    { npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/codex \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/codex "$(npm root -g)" && npm cache clean --force || \
      echo "WARN: OpenAI Codex CLI install failed — skipping"; }

# --- ccusage (pinned; report-only token-metering parallel run, #26111) ---
# The accepted token-metering design (docs/design/token-metering-ccusage.md)
# bundles an exact ccusage release in the image; Hive never fetches it at
# runtime and always runs it with --offline. Hive reads it only when
# tokens.source.mode is ccusage or hybrid, with tokens.source.ccusage.path
# /usr/local/bin/ccusage and version equal to this pin; the default (current)
# never runs it. --ignore-scripts: no postinstall code runs during the build.
# Keep CCUSAGE_VERSION in step with tokens.source.ccusage.version.
#
# ccusage ships its parser as a native binary in a platform sub-package, and
# npm unpacks it without the execute bit. The launcher sets the bit itself on
# first run, which only works for the file's owner: the hive server runs as a
# non-root user, so every run failed with "ccusage native binary is not
# executable: EPERM ... chmod" (#26111). Set the bit here, where the build is
# root, and fail this step if no native binary ends up executable.
ARG CCUSAGE_VERSION=20.0.20
COPY src/deploy/ccusage/package.json src/deploy/ccusage/package-lock.json /opt/hive/npm/ccusage/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/ccusage CCUSAGE_VERSION && \
    { npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/ccusage \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/ccusage "$(npm root -g)" && npm cache clean --force \
      && chmod 0755 /usr/local/lib/node_modules/ccusage/node_modules/@ccusage/*/bin/ccusage \
      && ls -l /usr/local/lib/node_modules/ccusage/node_modules/@ccusage/*/bin/ccusage || \
      echo "WARN: ccusage install failed — skipping (parallel run reports a source failure)"; }

# --- Layer 7: Claude Code (most frequent updates) ---
ARG CLAUDE_CODE_VERSION=2.1.358
# --ignore-scripts (kept, deliberately: no arbitrary postinstall runs during the
# build) skips claude-code's install.cjs, which is what LINKS the platform
# native binary into the package's bin/. The binary itself ships in the
# platform sub-package, so nothing is downloaded here — but without the link
# every invocation dies with:
#
#     Error: claude native binary not installed.
#
# i.e. the `claude` backend is unusable in the image. Run the vendor's own
# install step explicitly: still auditable (one named script, not "whatever any
# dependency wants"), and it writes into the global package dir, so the fix
# applies to every agent UID rather than one $HOME.
COPY src/deploy/claude-code/package.json src/deploy/claude-code/package-lock.json /opt/hive/npm/claude-code/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/claude-code CLAUDE_CODE_VERSION && \
    npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/claude-code \
    && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/claude-code "$(npm root -g)" && npm cache clean --force && \
    node /usr/local/lib/node_modules/@anthropic-ai/claude-code/install.cjs && \
    claude --version

# --- Layer 8: Goose CLI (canonical upstream after Goose's AAIF move) ---
# Installs from the OFFICIAL aaif-goose/goose repo, pinned to a fixed release and
# SHA-256-verified before extraction. Download failures are tolerated because
# Goose is an optional backend; checksum mismatches must hard-fail the build.
ARG GOOSE_VERSION=1.64.0
ARG GOOSE_SHA256_AMD64=a0a1f491f9adf74ed78ba81c0b75465aac3d7ff41dade4ff38c818336ad36b00
ARG GOOSE_SHA256_ARM64=a07eded07570c758fa02942dadbdb86a2496c9361fad800a51eeae352fe657e3
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) GOOSE_ARCH=x86_64; GOOSE_SHA256="$GOOSE_SHA256_AMD64" ;; \
      arm64) GOOSE_ARCH=aarch64; GOOSE_SHA256="$GOOSE_SHA256_ARM64" ;; \
      *) echo "unsupported arch for goose: $ARCH" >&2; exit 1 ;; \
    esac && \
    if curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors "https://github.com/aaif-goose/goose/releases/download/v${GOOSE_VERSION}/goose-${GOOSE_ARCH}-unknown-linux-gnu.tar.gz" -o /tmp/goose.tar.gz; then \
      echo "${GOOSE_SHA256}  /tmp/goose.tar.gz" | sha256sum -c - && \
      tar xz -C /usr/local/bin -f /tmp/goose.tar.gz && \
      chmod +x /usr/local/bin/goose && \
      rm -f /tmp/goose.tar.gz; \
    else \
      echo "WARN: Goose CLI download failed — skipping (backend: goose will be unavailable)"; \
    fi

# --- Layer 8.1: spektacular CLI (runs stage runner and Inbox -> RFC) ---
# Pinned hivecommons/spektacular release, SHA-256-verified before extraction,
# installed to /usr/local/bin/spektacular so inbox.spek.binary /
# runs.spektacular.binary resolve on PATH with no config. This is the ONLY
# spektacular install in the image (hivecommons/hive#20838: a second layer at
# another version used to overwrite it). The one pin serves both callers:
# Inbox -> RFC drives `init`, `spec new|goto|file` and the agent's spek-new
# skill, then files with `publish` (added in 0.30.0); runs read
# `status <name> --format json` and `plan file read <name> plan`
# (src/pkg/spektacular, whose PinnedVersion must match). spektacular never
# calls an LLM itself, so Inbox -> RFC always hands the item to an agent
# (inbox.spek.agent). Download failures are tolerated, as on v5 (the Inbox
# agent prompt then says to install it; the startup probe reports the binary
# absent and the runs hub executor fails each stage naming it rather than
# launching an agent, hivecommons/hive#20858). Checksum mismatches, and a
# downloaded binary that cannot run `--version`, hard-fail the build.
# Bump note: see src/docs/cli-pins.md (spektacular row); update the version,
# both digests (from the release's checksums.txt) and
# spektacular.PinnedVersion together. pkg/spektacular/pin_test.go fails when
# they disagree or when this file installs spektacular more than once.
ARG SPEKTACULAR_VERSION=0.35.0
ARG SPEKTACULAR_SHA256_AMD64=bfe94a2562bb1486d732292b31c74d6cfb89906dc496a458e227fa9c03bd2e04
ARG SPEKTACULAR_SHA256_ARM64=3ce8481d71d1d12cc9c4fe8ce2ad6f664563167352ad88f0d98f460cf28bc0e3
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) SPEK_ARCH=x86_64; SPEK_SHA256="$SPEKTACULAR_SHA256_AMD64" ;; \
      arm64) SPEK_ARCH=arm64; SPEK_SHA256="$SPEKTACULAR_SHA256_ARM64" ;; \
      *) echo "unsupported arch for spektacular: $ARCH" >&2; exit 1 ;; \
    esac && \
    mkdir -p /tmp/spek-dl && \
    if curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors "https://github.com/hivecommons/spektacular/releases/download/${SPEKTACULAR_VERSION}/spektacular_${SPEKTACULAR_VERSION}_linux_${SPEK_ARCH}.tar.gz" -o /tmp/spek-dl/spektacular.tar.gz; then \
      echo "${SPEK_SHA256}  /tmp/spek-dl/spektacular.tar.gz" | sha256sum -c - && \
      tar xz -C /usr/local/bin -f /tmp/spek-dl/spektacular.tar.gz spektacular && \
      chmod +x /usr/local/bin/spektacular && \
      /usr/local/bin/spektacular --version && \
      rm -rf /tmp/spek-dl; \
    else \
      echo "WARN: spektacular download failed - skipping (Inbox falls back to inbox.spek.agent)"; \
    fi

# --- Layer 8.1b: OpenSpec CLI (optional planning engine, runs.engine: openspec) ---
# Pinned Fission-AI/OpenSpec release, SHA-256-verified before extraction,
# installed to /usr/local/bin/openspec so runs.openspec.binary resolves on PATH
# with no config. The planning-engine selector (runs.engine: openspec) probes
# this binary, so an image without it reports the engine unavailable. This is
# the ONLY openspec install in the image. The release archives the bare
# `openspec` executable at the top level for both linux arches (glibc, which is
# what this Debian-based runtime uses; the -musl assets are not used here).
# src/pkg/openspec (whose PinnedVersion must match) always passes `--version`,
# which the pinned release answers with the bare version number ("2.3.0"), and
# reads `status <name> --format json` / `show --deltas --json` (see the runner
# comment). Download failures are tolerated, as for spektacular; checksum
# mismatches hard-fail. The extracted binary is also run with `--version` and
# must print the pin, except under QEMU, where the Bun-compiled binary can
# crash because the emulated CPU lacks AVX; that smoke is skipped there (the
# checksum still pins the artifact), so an emulated build does not fail on an
# emulator limitation.
# Bump note: see src/docs/cli-pins.md (openspec row); update the version, both
# digests (from the release's SHA256SUMS) and openspec.PinnedVersion together.
# pkg/openspec/pin_test.go fails when they disagree or when this file installs
# openspec more than once.
ARG OPENSPEC_VERSION=2.3.0
ARG OPENSPEC_SHA256_AMD64=2f6a191511e8dab2924a763cf83d4008a427a01b4ae7adc0b512e5e1bfcdfc59
ARG OPENSPEC_SHA256_ARM64=350545f9cdda2a5cccc57f53751ebdc25f7d9b639e22bfea7d549f2286f08551
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) OPENSPEC_ARCH=x64; OPENSPEC_SHA256="$OPENSPEC_SHA256_AMD64" ;; \
      arm64) OPENSPEC_ARCH=arm64; OPENSPEC_SHA256="$OPENSPEC_SHA256_ARM64" ;; \
      *) echo "unsupported arch for openspec: $ARCH" >&2; exit 1 ;; \
    esac && \
    mkdir -p /tmp/openspec-dl && \
    if curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors "https://github.com/Fission-AI/OpenSpec/releases/download/v${OPENSPEC_VERSION}/openspec-linux-${OPENSPEC_ARCH}.tar.gz" -o /tmp/openspec-dl/openspec.tar.gz; then \
      echo "${OPENSPEC_SHA256}  /tmp/openspec-dl/openspec.tar.gz" | sha256sum -c - && \
      tar xz -C /usr/local/bin -f /tmp/openspec-dl/openspec.tar.gz openspec && \
      chmod +x /usr/local/bin/openspec && \
      if V="$(/usr/local/bin/openspec --version 2>/dev/null)"; then \
        test "$V" = "${OPENSPEC_VERSION}" || { echo "openspec reports $V, want ${OPENSPEC_VERSION}" >&2; exit 1; }; \
      else \
        echo "WARN: openspec --version did not run here (QEMU cannot present the CPU features Bun needs); the SHA-256 above still pins the artifact"; \
      fi && \
      rm -rf /tmp/openspec-dl; \
    else \
      echo "WARN: openspec download failed - skipping (runs.engine: openspec will report the binary absent)"; \
    fi

# --- Layer 8.2: Quorum meeting MCP server (meetings, hivecommons/hive#18294) ---
# The pinned hivecommons/quorum release asset `quorum.mjs` (a single-file
# Node bundle), SHA-256-verified, installed to /usr/local/lib/quorum so the
# default meetings.quorum.binary resolves with no config. Quorum only runs
# when meetings.enabled is set. Discord's DAVE encryption needs the native
# @snazzah/davey module next to the bundle (per-platform prebuilt binaries,
# resolved by npm for the target arch); without it Quorum logs
# `discord disabled` and Discord tools answer platform_unavailable, so a
# failed davey install only warns. A checksum mismatch hard-fails the build.
# Bump note: see src/docs/cli-pins.md (quorum row); update QUORUM_VERSION and
# QUORUM_SHA256 together from the release's quorum.mjs.sha256, and
# QUORUM_DAVEY_VERSION from quorum's package-lock.json.
ARG QUORUM_VERSION=v0.8.0
ARG QUORUM_SHA256=84914efbb2512a6e5bc51ba8149ab88e5011384678465a20475dc4bb53e2bcdc
ARG QUORUM_DAVEY_VERSION=0.1.12
COPY src/deploy/davey/package.json src/deploy/davey/package-lock.json /usr/local/lib/quorum/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /usr/local/lib/quorum QUORUM_DAVEY_VERSION && \
    if [ -n "${QUORUM_VERSION}" ]; then \
      test -n "${QUORUM_SHA256}" || { echo "QUORUM_SHA256 is required with QUORUM_VERSION" >&2; exit 1; } && \
      mkdir -p /usr/local/lib/quorum && \
      curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors "https://github.com/hivecommons/quorum/releases/download/${QUORUM_VERSION}/quorum.mjs" -o /tmp/quorum.mjs && \
      echo "${QUORUM_SHA256}  /tmp/quorum.mjs" | sha256sum -c - && \
      install -m 0644 /tmp/quorum.mjs /usr/local/lib/quorum/quorum.mjs && \
      rm -f /tmp/quorum.mjs && \
      ( npm ci --ignore-scripts --no-audit --no-fund --install-strategy=nested --prefix /usr/local/lib/quorum \
        || echo "WARN: @snazzah/davey install failed - Discord meetings unavailable in this image" ) && \
      ( npm cache clean --force >/dev/null 2>&1 || true ); \
    else \
      echo "QUORUM_VERSION unset - skipping the quorum bundle (meetings unavailable in this image)"; \
    fi

# --- Layer 8.25: Google Antigravity CLI (backend: agy) ---
# The vendor distributes a self-contained Linux executable, not an npm package.
# Pin the version, build ID, and SHA-512 from its public updater manifest; do
# not use the mutable manifest at image-build time. The CLI requires a
# pre-authenticated Google OAuth session in $HOME/.gemini: the image supplies
# only the binary, while an operator seeds that persistent state (a pod cannot
# complete the interactive OAuth flow itself). This enables a self-hosted Hive
# controller to use its configured agy fallback rung without pretending that
# generic contributor containers can bootstrap Google login.
ARG AGY_VERSION=1.6.4
ARG AGY_BUILD=4620199824064512
ARG AGY_SHA512_AMD64=ec5844c3130cd78b9ccdb10ec9bf6f6ec960933b4cc3efe7c23c6a80b4635591d2a4b3cc9d8e25c5afe0b60adddca3452cbea67112bade42f09240ad5e1d3272
ARG AGY_SHA512_ARM64=4ccca64dd7eb8aafcc0513350f4d7f3b46c71c2a71751eca329a0c492b4c59fe627d9e741786dcba0fb02c70143747392eb1380573ce0629690868afee409265
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64|x86_64) AGY_URL_ARCH=x64; AGY_FILE_ARCH=x64; AGY_SHA512="$AGY_SHA512_AMD64" ;; \
      arm64|aarch64) AGY_URL_ARCH=arm; AGY_FILE_ARCH=arm64; AGY_SHA512="$AGY_SHA512_ARM64" ;; \
      *) echo "unsupported arch for agy: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors \
      -o /tmp/agy.tar.gz "https://storage.googleapis.com/antigravity-public/antigravity-cli/${AGY_VERSION}-${AGY_BUILD}/linux-${AGY_URL_ARCH}/cli_linux_${AGY_FILE_ARCH}.tar.gz" && \
    echo "${AGY_SHA512}  /tmp/agy.tar.gz" | sha512sum -c - && \
    tar xzf /tmp/agy.tar.gz -C /tmp && \
    install -m 0755 /tmp/antigravity /usr/local/bin/agy && \
    rm -f /tmp/agy.tar.gz /tmp/antigravity && \
    agy --version

# --- Layer 8.27: OMP CLI (Oh My Pi — backend: omp) ---
# Mirrored from Dockerfile.contributor so hub agents can launch backend: omp.
# Downloads are optional like Goose/agy, but checksum mismatches are fatal.
ARG OMP_VERSION=19.9.0
ARG OMP_SHA256_AMD64=567e8faef49761125e8ac6e0e6c02b299c2ca38d9d696f151d130da4d577d142
ARG OMP_SHA256_ARM64=7fddf0afd244832e5320b4007c00464dd5648f1b217579058163006ec5548524
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" \
  && case "$ARCH" in \
       amd64|x86_64) OMP_ASSET=omp-linux-x64; OMP_SHA256="$OMP_SHA256_AMD64" ;; \
       arm64|aarch64) OMP_ASSET=omp-linux-arm64; OMP_SHA256="$OMP_SHA256_ARM64" ;; \
       *) echo "unsupported arch for omp: $ARCH" >&2; exit 1 ;; \
     esac \
  && if curl -fsSL --retry 60 --retry-delay 10 --retry-max-time 600 --retry-connrefused --retry-all-errors \
       --connect-timeout 15 --speed-limit 1024 --speed-time 30 --max-time 600 \
       "https://github.com/can1357/oh-my-pi/releases/download/v${OMP_VERSION}/${OMP_ASSET}" \
       -o /tmp/omp; then \
       echo "${OMP_SHA256}  /tmp/omp" | sha256sum -c - \
       && install -m 0755 /tmp/omp /usr/local/bin/omp \
       && rm -f /tmp/omp \
       && omp --version; \
     else \
       echo "WARN: omp download failed — skipping (backend: omp will be unavailable)"; \
     fi

# --- OpenCode CLI (backend: opencode) ---
# Shipped in the hub/spoke image so agents can launch backend: opencode (parity with Dockerfile.contributor; keep the two layers identical).
# The release tarball holds one self-contained executable (`opencode`). Pins are
# the digests GitHub publishes for the glibc linux-x64 / linux-arm64 assets of
# anomalyco/opencode v2.5.1; bump OPENCODE_VERSION and both digests together.
# Download failures are tolerated like Goose/agy/omp (the backend is optional and
# a Releases outage must not block every other backend's image); checksum
# mismatches never are. No credential is baked in: opencode reads
# $XDG_DATA_HOME/opencode/auth.json or provider env vars, and its bundled
# `opencode/*-free` models need none.
ARG OPENCODE_VERSION=2.5.1
ARG OPENCODE_SHA256_AMD64=44fb9fb3de611c98ea42a1f5b5fc016952044f69afafd392b86f867b64291def
ARG OPENCODE_SHA256_ARM64=6afc1b953127381518082622e338aec53d4f11f4840d99c3123e3b8845f23372
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" \
  && case "$ARCH" in \
       amd64|x86_64) OPENCODE_ASSET=opencode-linux-x64; OPENCODE_SHA256="$OPENCODE_SHA256_AMD64" ;; \
       arm64|aarch64) OPENCODE_ASSET=opencode-linux-arm64; OPENCODE_SHA256="$OPENCODE_SHA256_ARM64" ;; \
       *) echo "unsupported arch for opencode: $ARCH" >&2; exit 1 ;; \
     esac \
  && if curl -fsSL --retry 60 --retry-delay 10 --retry-max-time 600 --retry-connrefused --retry-all-errors \
       --connect-timeout 15 --speed-limit 1024 --speed-time 30 --max-time 600 \
       "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/${OPENCODE_ASSET}.tar.gz" \
       -o /tmp/opencode.tgz; then \
       echo "${OPENCODE_SHA256}  /tmp/opencode.tgz" | sha256sum -c - \
       && tar -xzf /tmp/opencode.tgz -C /tmp opencode \
       && install -m 0755 /tmp/opencode /usr/local/bin/opencode \
       && rm -f /tmp/opencode /tmp/opencode.tgz \
       && opencode --version; \
     else \
       echo "WARN: opencode download failed — skipping (backend: opencode will be unavailable)"; \
     fi

# --- Layer 8.3: Muse Code CLI (backend: muse) ---
# Meta distributes a self-contained executable, not an npm package. The public
# installer (`https://dev.meta.ai/install.sh`) drops a *launcher* that resolves
# the current release at runtime and verifies a checksum only when the server
# volunteers one — that pins nothing, so it is deliberately NOT used here.
# Instead, fetch the exact per-arch artifact and SHA-256 from the release
# manifest, the same posture as the agy layer above:
#   https://lookaside.facebook.com/lookaside/muse/download/?channel=muse&version=${MUSE_VERSION}&file=manifest.json
#
# SIZE: this is a ~250-265 MB static binary per arch — by far the largest CLI
# layer in this image. That cost is deliberate and worth stating: muse is the
# only backend besides Claude Code that brings its own OS sandbox
# (bubblewrap/seccomp on Linux), so it is the one fallback rung that does not
# trade confinement for availability.
#
# Auth is NOT baked in: muse needs META_API_KEY in the environment, or a
# credential at $HOME/.config/muse/auth.json seeded by an operator
# (`muse login` / `muse auth set --api-key-stdin`). The image supplies only the
# binary, exactly as the agy layer does for Google OAuth.
ARG MUSE_VERSION=1.5.5-R11585.1
ARG MUSE_SHA256_AMD64=cd34211ca3e22a1847108c0ea2631a54f5e682b5c4ccda2312443685cde409af
ARG MUSE_SHA256_ARM64=ca1f71034563d1542d8a0d3a78cf1f2ecc1aa9342fa2976de66de3f04e102a13
RUN ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64|x86_64) MUSE_FILE=muse-x86-linux; MUSE_SHA256="$MUSE_SHA256_AMD64" ;; \
      arm64|aarch64) MUSE_FILE=muse-aarch64-linux; MUSE_SHA256="$MUSE_SHA256_ARM64" ;; \
      *) echo "unsupported arch for muse: $ARCH" >&2; exit 1 ;; \
    esac && \
    curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors \
      -o /tmp/muse "https://lookaside.facebook.com/lookaside/muse/download/?channel=muse&version=${MUSE_VERSION}&file=${MUSE_FILE}" && \
    echo "${MUSE_SHA256}  /tmp/muse" | sha256sum -c - && \
    install -m 0755 /tmp/muse /usr/local/bin/muse && \
    rm -f /tmp/muse && \
    muse --version

# --- Layer 8.5: pi CLI (@earendil-works/pi-coding-agent — backend: pi) ---
# Installed from the committed lockfile (src/deploy/pi), like cline in Layer 5:
# pi ships no lockfile, so `npm install pi@X` resolves its whole dependency
# tree again on every build, and a dependency that is mid-publish fails the
# install (#27712: an ETARGET for @aws-sdk/credential-provider-login on
# 2026-12-28). This layer tolerates a failed install, so in that window the
# image would have been built without pi and said nothing. `npm ci` resolves
# nothing, so a new publish can neither change nor break the build. The drift
# check fails the build if the lockfile's pi pin and PI_VERSION are bumped
# apart (src/scripts/cli-pin-bump.sh moves both). Keep in sync with
# src/Dockerfile.contributor.
# The install itself stays tolerant of failure like the copilot/codex layers:
# agents configured for backend: pi simply won't launch if this is absent,
# same degradation as any other missing backend binary.
ARG PI_VERSION=1.12.0
COPY src/deploy/pi/package.json src/deploy/pi/package-lock.json /opt/hive/pi/
RUN node -e 'const lock=require("/opt/hive/pi/package-lock.json"); const pinned=lock.packages["node_modules/@earendil-works/pi-coding-agent"].version; if(pinned!==process.env.PI_VERSION){console.error("src/deploy/pi lockfile pins pi-coding-agent@"+pinned+" but PI_VERSION="+process.env.PI_VERSION+" - bump them together"); process.exit(1)}' && \
    { npm ci --ignore-scripts --no-fund --no-audit --prefix /opt/hive/pi && npm cache clean --force && \
      ln -sf /opt/hive/pi/node_modules/.bin/pi /usr/local/bin/pi || \
      echo "WARN: pi CLI install failed — skipping"; }

# pi-kiro-api: the Kiro API-key provider (kiro-api-key/* models). pi only
# auto-discovers packages under each agent's ~/.pi/agent, so the image ships
# one global copy and the crux launcher loads it with `pi -e <dir>` when
# /usr/local/lib/node_modules/pi-kiro-api/package.json exists (piLaunchCmd).
# No agent home is seeded or overwritten. --legacy-peer-deps keeps npm from
# installing the @earendil-works/pi-ai peer: pi supplies it at load time, and
# a physical copy would bypass pi's extension module mapping. Tolerant of
# failure like the pi layer above: pi still launches, Kiro models stay
# unavailable.
ARG PI_KIRO_API_VERSION=0.3.1
COPY src/deploy/pi-kiro-api/package.json src/deploy/pi-kiro-api/package-lock.json /opt/hive/npm/pi-kiro-api/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/pi-kiro-api PI_KIRO_API_VERSION && \
    { npm ci --ignore-scripts --legacy-peer-deps --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/pi-kiro-api \
      && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/pi-kiro-api "$(npm root -g)" && npm cache clean --force || \
      echo "WARN: pi-kiro-api install failed, skipping"; }

# --- Layer 9: Bob CLI (IBM bobshell — backend: bob) ---
# bobshell is NOT published to the public npm registry; it is distributed as a
# tarball from IBM Cloud Object Storage. The vendor's documented host install is
# `curl https://bob.ibm.com/download/bobshell.sh | bash`, but that script merely
# resolves the latest version and npm-installs the same tarball. We install the
# tarball directly at a pinned version instead: piping a remote script into the
# build would be unpinned and unauditable, and inconsistent with the copilot /
# claude / goose layers above.
# The tarball is one artifact for every platform (no os/cpu fields): the
# vendor resolves the current version from bobshell2-version.txt next to the
# tarball and publishes a .tgz.sha256 beside it, which is where the digest
# below is cross-checked. As of 2.x the bundle carries a single x86-64
# vscode-policy-watcher.node that dist/bob.js requires lazily (only when the
# policy watcher is used), so the same layer still serves linux/amd64 and
# linux/arm64.
# package.json declares "bin": {"bob": "dist/bob.js"} — npm therefore creates
# the bob bin entry in the locked prefix. Link it into /usr/local/bin for
# the agent launcher (manager.go maps "bob" -> "bob").
ARG BOBSHELL_VERSION=2.0.5
ARG BOBSHELL_BASE_URL=https://s3.us-south.cloud-object-storage.appdomain.cloud/bob-shell
ARG BOBSHELL_SHA256_AMD64=eff232eb1b69f34f984ddd295e6960470058ca922b1c751879c5a8d06199f566
ARG BOBSHELL_SHA256_ARM64=eff232eb1b69f34f984ddd295e6960470058ca922b1c751879c5a8d06199f566
# Tolerant of download failure now, like the copilot/codex/goose/pi layers
# above (issue #5203) — IBM COS (s3.us-south.cloud-object-storage.appdomain.cloud)
# has gone unreachable for multi-minute windows three times in one day
# (#4941, then recurred post-fix; CI runs 32990236986, 33072306789,
# 33132187354, 33322522386), and no retry ladder can ride out an outage that
# outlasts it — every one of #4941's added attempts hit
# "Connection timed out after 15002 ms" across ~175s, i.e. the endpoint was
# down for the whole window, not flaking.
#
# This used to be deliberately hard-fail-only, because a hive configured with
# backend "bob" passed config validation (validBackends in pkg/config) and
# then failed at launch with no honest signal — a silent trap that cost real
# debugging time. That trap is now closed at the launch site instead of at
# image-build time: crux/agent/manager.go's launchInTmux resolves the backend
# binary via exec.LookPath BEFORE any bob-specific logic runs, and on a miss
# marks the agent StateFailed, records LastError, logs a warning, writes a
# banner into the agent's own tmux pane, and emits an AuditAgentStartFailed
# event — all before the agent could ever appear to be silently stuck. A
# soft-failed bobshell layer now degrades exactly the same way a soft-failed
# Goose layer already does: the backend is honestly reported unavailable per
# agent, at launch, not silently absent with no signal anywhere (the failure
# mode #5048 describes for a different backend, agy).
#
# Checksum mismatches are still never tolerated — the || only covers the
# curl download step, not the verify/install steps, so a tampered or
# corrupted tarball still hard-fails the build exactly as before.
# Per-attempt bounds (--connect-timeout/--speed-time/--max-time) still kill
# stalled IBM COS connections so a single hung attempt cannot consume the
# whole retry budget on its own (issue #4941).
# The verified tarball still declares registry dependencies. Lock those too.
COPY src/deploy/bobshell/package.json src/deploy/bobshell/package-lock.json /opt/hive/npm/bobshell/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/bobshell BOBSHELL_VERSION && \
    ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    case "$ARCH" in \
      amd64) BOBSHELL_SHA256="$BOBSHELL_SHA256_AMD64" ;; \
      arm64) BOBSHELL_SHA256="$BOBSHELL_SHA256_ARM64" ;; \
      *) echo "unsupported arch for bobshell: $ARCH" >&2; exit 1 ;; \
    esac && \
    if curl -fsSL --retry 60 --retry-delay 10 --retry-max-time 600 --retry-connrefused --retry-all-errors \
      --connect-timeout 15 --speed-limit 1024 --speed-time 30 --max-time 180 \
      -o /opt/hive/npm/bobshell/bobshell.tgz "${BOBSHELL_BASE_URL}/bobshell-${BOBSHELL_VERSION}.tgz"; then \
      echo "${BOBSHELL_SHA256}  /opt/hive/npm/bobshell/bobshell.tgz" | sha256sum -c - && \
      npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/bobshell \
    && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/bobshell "$(npm root -g)" && \
      npm cache clean --force && \
      which bob && \
      rm -f /opt/hive/npm/bobshell/bobshell.tgz; \
    else \
      echo "WARN: Bob CLI download failed — skipping (backend: bob will be unavailable)"; \
    fi

# --- Application layers ---
ENV HOME=/home/dev

# Proxy dependencies (only re-runs when package.json or package-lock.json
# changes). Installed with `npm ci` from the committed lockfile, like cline
# (Layer 5) and pi (Layer 8.5) (#24912, #27712): `npm install` re-resolves the
# dependency tree on every build, so the shipped set is not enforced to match
# the reviewed lockfile, and a dependency that is mid-publish can fail the
# install outright. The lockfile COPY carries no glob: a missing lockfile
# fails the build instead of silently degrading to re-resolution (#28472).
# A failed install hard-fails the image build — unlike the optional backend
# CLIs above, the proxy is not optional: an image built without
# /opt/hive/proxy/node_modules ships a proxy that cannot start (`require` of
# express fails at runtime), so there is no honest degradation to report.
# The #16667-style retry loop stays for transient tarball-fetch failures.
COPY src/proxy/package.json src/proxy/package-lock.json /opt/hive/proxy/
RUN attempt=1; \
    until npm ci --omit=dev --ignore-scripts --no-fund --no-audit --prefix /opt/hive/proxy; do \
      status=$?; \
      if [ "$attempt" -ge 4 ]; then exit "$status"; fi; \
      echo "Proxy dependency install failed (attempt $attempt/4); retrying in 60s" >&2; \
      sleep 60; \
      attempt=$((attempt + 1)); \
    done \
    && npm cache clean --force

# Cache-buster: re-declare in the final stage so COPY layers below
# are invalidated on every commit.
ARG GIT_HASH=unknown

# Go toolchain for agents. The wrapper below blocks in-pod test/vet
# execution by agents while preserving build/fmt/mod/etc.
COPY --from=agent-go /usr/local/go /usr/local/go
RUN mv /usr/local/go/bin/go /usr/local/go/bin/go-real && /usr/local/go/bin/go-real version
ENV PATH="/usr/local/go/bin:${PATH}"

COPY --from=builder /hive /usr/local/bin/hive
COPY --from=builder /bd /usr/local/bin/bd
COPY --from=builder /hive-backup /usr/local/bin/hive-backup
# The hive doctor's only issue-write path (hivecommons/hive#24939): enforces
# the duplicate search and the per-run and per-hive per-day caps that the
# contributor-run doctor relies on.
COPY --from=builder /hive-doctor-file /usr/local/bin/hive-doctor-file
# crux (#13536, src/docs/crux-cli.md): the agent runtime's own CLI. Ships in
# the image so an operator can `crux ps` / `crux logs` against a definition
# set inside the container without the dashboard.
COPY --from=builder /crux /usr/local/bin/crux
# Built-in Inbox transcription: the hive-whisper sandbox launcher and the
# whisper.cpp + LGPL FFmpeg engine from the whisper-builder stage. They run as
# the dedicated hive-transcribe uid (created below), never as dev.
COPY --from=builder /hive-whisper /usr/local/bin/hive-whisper
# Inbox PDF uploads are parsed out of process by the hive-pdftext sandbox
# (pure Go, github.com/ledongthuc/pdf), as the same hive-transcribe uid.
COPY --from=builder /hive-pdftext /usr/local/bin/hive-pdftext
# Bob PreToolUse hook that enforces per-agent command deny rules (#24445).
COPY --from=builder /hive-bob-guard /usr/local/bin/hive-bob-guard
COPY --from=whisper-builder /opt/hive-whisper /opt/hive-whisper

# Go security scanners for the sec-check lane (#18192); built in the
# go-sec-tools stage above. Both call `go list` through the go-wrapper.sh shim
# installed below, which passes every subcommand except test/vet through.
COPY --from=go-sec-tools /out/govulncheck /usr/local/bin/govulncheck
COPY --from=go-sec-tools /out/gosec /usr/local/bin/gosec

# #5646 — hivectl travels in the image as CARGO, not as part of the runtime.
# It is the host-side client of the dashboard API, and the whole premise of
# that client (see #4907) is that it is not a second implementation of Hive
# logic — so it deliberately does NOT go into /usr/local/bin: nothing inside
# the container should run it against itself over loopback. It sits at a
# well-known non-PATH location so bin/hive-podman-setup.sh can `podman cp` it
# onto the host, which is the only supported way to obtain hivectl on
# image-based hosts (Silverblue/Bluefin, RHEL image mode) where a Go toolchain
# cannot be installed. Extracting from the image the deployment already runs
# means the client can never be a different version than the server.
# src/deploy/test_hivectl_extraction_contract.sh pins this path to the one the
# installer extracts, so the two cannot drift apart silently.
COPY --from=builder /hivectl /usr/local/share/hive/hivectl
COPY --from=builder /hive-admin-mcp /usr/local/share/hive/hive-admin-mcp

# #3760 — defeat the BuildKit/overlayfs metacopy redirect on the cross-stage
# COPY above. When BuildKit builds these images it can emit a layer where a
# file brought in by `COPY --from` is stored as an overlay *metacopy redirect*
# (a size-0 upper entry with a trusted.overlay.redirect / metacopy xattr that
# points at the lower data). On the CI runner's docker/runc this execs fine,
# but on the fleet's runtimes — containerd/k3s and rootless podman, both on the
# overlayfs snapshotter — the kernel presents the redirected file as
# NON-EXECUTABLE at its image path (bare EPERM at execve) until it is copied up
# to the writable upper layer. That is precisely why the reporter saw
# `cp /usr/local/bin/hive /tmp/hx && /tmp/hx --version` succeed while running it
# in place failed: the `cp` forces a copy-up that materializes the real bytes.
#
# Rewriting the binary here — a plain read+write to a NEW inode in THIS stage —
# lands the full bytes freshly on this stage's own top layer, so the shipped
# layer contains real file data with no cross-stage overlay redirect. The exec
# bit is reasserted for good measure. This is robust regardless of buildx
# attestation/OCI-index flags; the workflow-side `provenance:false / sbom:false`
# change (which stops the OCI-index form that enables the metacopy layout in the
# first place) and this rewrite are independent, belt-and-suspenders defenses.
RUN for b in /usr/local/bin/hive /usr/local/bin/bd /usr/local/bin/hive-backup /usr/local/bin/hive-doctor-file \
             /usr/local/bin/crux /usr/local/share/hive/hivectl /usr/local/share/hive/hive-admin-mcp \
             /usr/local/bin/govulncheck /usr/local/bin/gosec /usr/local/bin/hive-whisper \
             $(find /opt/hive-whisper -type f); do \
      cp --remove-destination "$b" "$b.fresh" && \
      mv -f "$b.fresh" "$b" && \
      chmod 0755 "$b"; \
    done && \
    /usr/local/bin/gosec -version >/dev/null && \
    /opt/hive-whisper/bin/whisper-cli --help >/dev/null 2>&1 && \
    /opt/hive-whisper/bin/ffmpeg -hide_banner -version >/dev/null && \
    /usr/local/bin/hive-whisper -version >/dev/null

# hive-transcribe: the uid the hive-whisper sandbox decodes and transcribes
# untrusted recordings as. No home, no shell, no supplementary groups, so a
# decoder exploit cannot read /data, dev's credentials or an agent's tree; the
# hive (dev) reaches it through su-exec and hands the audio over stdin and
# the model as an inherited read-only file descriptor.
ARG HIVE_TRANSCRIBE_UID=1901
RUN useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin \
      --uid "${HIVE_TRANSCRIBE_UID}" --user-group hive-transcribe \
 && [ "$(id -u hive-transcribe)" = "${HIVE_TRANSCRIBE_UID}" ] \
 && [ -z "$(id -Gn hive-transcribe | tr ' ' '\n' | grep -vx hive-transcribe)" ]

COPY src/proxy/ /opt/hive/proxy/

COPY src/pkg/dashboard/static/index.html /opt/hive/proxy/public/

COPY dashboard/ /opt/hive/dashboard/
RUN chmod +x /opt/hive/dashboard/publish-snapshot*.sh

COPY examples/kubestellar/hive-project.yaml /etc/hive/hive-project.yaml
COPY examples/acmm/ /opt/hive/examples/acmm/
COPY examples/agents/ /opt/hive/examples/agents/
COPY src/pkg/config/packs/ /opt/hive/packs/
COPY src/deploy/data/ /opt/hive/seed-data/
COPY src/deploy/ttyd-tmux.sh /usr/local/bin/ttyd-tmux.sh
COPY src/deploy/hive-panes.sh /usr/local/bin/hive-panes
COPY bin/gh-app-token.sh bin/hive-config.sh bin/agent-launch.sh bin/git-credential-hive.sh /usr/local/bin/
# SECURITY (#4045): sourced (not executed) by every shell in an agent's process
# tree — via BASH_ENV/ENV from agent-launch.sh for non-interactive tool shells,
# and via the /etc/bash.bashrc guard below for interactive ones — to unset the
# GitHub credentials backend CLIs re-export into the shells they spawn. No exec
# bit on purpose: it must only ever be sourced.
COPY bin/agent-env-scrub.sh /usr/local/bin/agent-env-scrub.sh
COPY bin/hive-open-pr.sh /usr/local/bin/hive-open-pr
COPY bin/hive-open-issue.sh /usr/local/bin/hive-open-issue
COPY bin/hive-merge.sh /usr/local/bin/hive-merge
COPY bin/hive-review.sh /usr/local/bin/hive-review
COPY bin/hive-topic.sh /usr/local/bin/hive-topic
COPY bin/hive-push-branch.sh /usr/local/bin/hive-push-branch
COPY bin/hive-clone.sh /usr/local/bin/hive-clone
# Read-only agent health for the supervisor, answered by the hive (#20372).
COPY bin/hive-status.sh /usr/local/bin/hive-status
# Task workflow step reports, answered by the hive (#20642).
COPY bin/hive-step-done.sh /usr/local/bin/hive-step-done
COPY bin/hive-step-progress.sh /usr/local/bin/hive-step-progress
COPY bin/hive-baseline-check.sh /usr/local/bin/hive-baseline-check.sh
# The sec-check lane's known-vulnerability sweep over every repository.
COPY bin/cve-sweep.py /usr/local/bin/hive-cve-sweep
# issue-coauthor prints the Co-authored-by trailer that credits an issue's
# author. Default policies tell agents to run `issue-coauthor --amend <n>`, and
# hive-open-pr uses it to check the trailer; it needs only bash, gh and git.
COPY src/scripts/issue-coauthor.sh /usr/local/bin/issue-coauthor
COPY bin/gh-wrapper.sh /usr/local/bin/gh
# Compact `gh --json` projections for the common read verbs (#12127); runs the
# wrapper above, so every gate still applies — it is a projection, not a bypass.
COPY bin/hive-gh.sh /usr/local/bin/hive-gh
COPY bin/go-wrapper.sh /usr/local/go/bin/go
# SDK-based copilot model discovery helper (see Layer 3b). Invoked as
# `node /usr/local/bin/copilot-models.mjs` by the dashboard, so no exec bit.
COPY bin/copilot-models.mjs /usr/local/bin/copilot-models.mjs
COPY config/backends.conf /usr/local/etc/hive/backends.conf
# SECURITY (#4045): interactive-shell arm of the agent credential scrub.
# BASH_ENV (exported by agent-launch.sh) only reaches NON-interactive shells;
# an interactive bash a backend CLI spawns for the agent reads
# /etc/bash.bashrc instead. Gated on the agent-identity env agent-launch.sh
# exports, so an operator's own `kubectl exec` shell is untouched. Shares the
# chmod layer above it (one RUN, one layer: the runtime image rides close to
# docker's 125-layer chain-depth cap, which every stock daemon enforces on
# pull and load).
RUN chmod +x /usr/local/bin/ttyd-tmux.sh /usr/local/bin/hive-panes /usr/local/bin/gh-app-token.sh \
    /usr/local/bin/hive-cve-sweep \
    /usr/local/bin/hive-config.sh /usr/local/bin/agent-launch.sh /usr/local/bin/gh /usr/local/go/bin/go \
    /usr/local/bin/git-credential-hive.sh /usr/local/bin/hive-open-pr /usr/local/bin/hive-open-issue /usr/local/bin/hive-merge /usr/local/bin/hive-review /usr/local/bin/hive-topic \
    /usr/local/bin/hive-push-branch /usr/local/bin/hive-clone /usr/local/bin/hive-gh /usr/local/bin/hive-status /usr/local/bin/hive-step-done /usr/local/bin/hive-step-progress \
    /usr/local/bin/hive-baseline-check.sh /usr/local/bin/issue-coauthor \
    && printf '\n# hive #4045: scrub backend-exported GitHub credentials from agent shells\n[ -n "${HIVE_AGENT:-}${HIVE_AGENT_ID:-}" ] && . /usr/local/bin/agent-env-scrub.sh || true\n' >> /etc/bash.bashrc

# SECURITY (audit F5-egress / refs #2674, #2678, #3760): the hive process needs
# CAP_NET_ADMIN in its EFFECTIVE set so the MITM proxy can stamp SO_MARK on its
# own upstream dials and be exempted from the forced-egress iptables REDIRECT
# (on OpenShift/OVN xt_owner is ABSENT, so the owner-UID exemptions silently fail
# to load and SO_MARK is the ONLY remaining exemption — observed live on the heartbeat-only cluster,
# where the proxy's own :443 dials looped into the REDIRECT and 502'd every forge
# request). setsockopt(SO_MARK) requires CAP_NET_ADMIN in the caller's EFFECTIVE
# set, and the hive process is dropped to non-root `dev`.
#
# WHY NOT A FILE CAPABILITY (the previous approach — deliberately removed)
# A `setcap cap_net_admin+ep /usr/local/bin/hive` file capability is recomputed
# by the kernel AT execve, and the kernel REFUSES to exec a binary whose file
# caps it cannot fully grant from the current BOUNDING set. NET_ADMIN is NOT in
# the default docker/podman/containerd bounding set, so on any self-hosted spoke
# (k3s, rootless podman) execve of the capped binary fails with a bare EPERM —
# the crash-loop diagnosed in #3760 (the overlayfs metacopy diagnosis was a red
# herring for THIS symptom: even after the metacopy rewrite above, the file cap
# alone EPERMs wherever the bounding set lacks NET_ADMIN). A file capability and
# "execs everywhere" are fundamentally incompatible, so the file cap is GONE and
# the binary ships with NO security.capability xattr.
#
# HOW NET_ADMIN REACHES hive INSTEAD (see src/deploy/entrypoint.sh)
# The entrypoint reads its own CapBnd (bounding set) at the privilege-drop point
# and, ONLY when CAP_NET_ADMIN is present (managed OKE/OpenShift spokes grant it
# via SCC/PSA), drops to `dev` with
# `setpriv --inh-caps +net_admin --ambient-caps +net_admin` so hive inherits
# NET_ADMIN in its EFFECTIVE+AMBIENT set — SO_MARK works exactly as before.
# BOTH flags are required (#3874): the kernel only permits an ambient bit that
# is also in the INHERITABLE set, and setpriv applies --ambient-caps AFTER the
# UID change (when pI is already zeroed), so `--ambient-caps` alone exits 0
# while silently leaving CapAmb=0x0. When the bounding set LACKS it (self-hosted/rootless), the entrypoint
# does NOT attempt the raise (setpriv would error) and falls back to plain
# `gosu dev`: the binary execs fine (no file cap to block it) and the proxy's
# SO_MARK path degrades gracefully (src/crux/proxy/github_proxy.go logs once and
# dials unmarked). setpriv comes from util-linux, installed in Layer 1.

# --- Nous framework (strategist experiment engine) ---
RUN (apt-get update && apt-get install -y --no-install-recommends \
    python3 python3-venv python3-pip jq && rm -rf /var/lib/apt/lists/*) || \
    echo "WARN: apt-get failed — Nous framework will not be available"
COPY bin/nous-runner.sh bin/nous-sync.py bin/nous-hive-gate.py bin/nous-install.sh /tmp/hive/bin/
RUN chmod +x /tmp/hive/bin/*.sh
COPY examples/kubestellar/nous-campaign.yaml examples/kubestellar/nous-governor-campaign.yaml examples/kubestellar/nous-repo-campaign.yaml /etc/hive/
# Pinned (issue #6479 — the #3340 pins were lost in the v2→src migration):
# unpinned pip installs pull whatever PyPI serves at build time, breaking
# reproducibility and exposing every image build to a malicious release.
ARG PYYAML_VERSION=6.0.3
RUN mkdir -p /var/run/nous/governor /var/run/nous/repo /data/nous/governor /data/nous/snapshots /opt/nous && \
    { pip3 install --no-cache-dir --break-system-packages "pyyaml==${PYYAML_VERSION}" 2>/dev/null || \
      pip3 install --no-cache-dir "pyyaml==${PYYAML_VERSION}" 2>/dev/null || \
      echo "WARN: system pyyaml install failed"; }

# --- Layer 10: Spec Kit CLI (optional planning engine, runs.engine: speckit) ---
# Pinned github/spec-kit release, whose `specify` CLI is published as the
# specify-cli wheel on PyPI. The exact wheel for the pinned version is
# downloaded from PyPI and its SHA-256 checked before install, so PyPI (or a
# mirror) cannot swap the artifact under a fixed version. The wheel installs
# the `specify` console script on PATH, which is what runs.speckit.binary
# resolves, and this is the ONLY specify install in the image (the old
# specify-cli requirement pinned at 1.0.5 here was replaced; nothing else
# installed it).
# The wheel is py3-none-any, so one digest covers amd64 and arm64; its
# Requires-Dist pins (click, json5, lark, mcp, packaging, pathspec, pydantic,
# pyyaml, readchar, rich, typer) are resolved by pip from the wheel metadata,
# the same posture as the pyyaml pin above. src/pkg/speckit (whose
# PinnedVersion must match) probes `specify version --json` and reads
# cli_version. Checksum mismatches, or a binary that reports another version,
# hard-fail the build; a failed download is tolerated, as for spektacular.
# Bump note: see src/docs/cli-pins.md (specify row); update the version, the
# wheel directory and digest (from the PyPI release files) and
# speckit.PinnedVersion together. pkg/speckit/pin_test.go fails when they
# disagree or when a Dockerfile installs specify more than once.
ARG SPECIFY_CLI_VERSION=1.4.9
ARG SPECIFY_CLI_SHA256=7c55e5672dd696f28517c506c893c096ea95642452bc3008b042c1021c37451b
ARG SPECIFY_CLI_WHEEL_DIR=packages/e8/b6/e2eb6b501d7a6c6de7f8870e7169f1ad1f09c2120a488f26fc374ece3685
RUN WHEEL="/tmp/specify-dl/specify_cli-${SPECIFY_CLI_VERSION}-py3-none-any.whl" && \
    mkdir -p /tmp/specify-dl && \
    if curl -fsSL --retry 30 --retry-delay 10 --retry-max-time 300 --retry-connrefused --retry-all-errors "https://files.pythonhosted.org/${SPECIFY_CLI_WHEEL_DIR}/specify_cli-${SPECIFY_CLI_VERSION}-py3-none-any.whl" -o "$WHEEL"; then \
      echo "${SPECIFY_CLI_SHA256}  $WHEEL" | sha256sum -c - && \
      (pip3 install --no-cache-dir --break-system-packages "$WHEEL" 2>/dev/null || \
       pip3 install --no-cache-dir "$WHEEL") && \
      specify version --json | grep -q "\"cli_version\": \"${SPECIFY_CLI_VERSION}\"" && \
      rm -rf /tmp/specify-dl; \
    else \
      echo "WARN: spec-kit (specify-cli) download failed - skipping (runs.engine: speckit will report the binary absent)"; \
    fi
# pluk (TypeScript): structured event streaming for AI agent tmux sessions.
# No fallback to the superseded @kubestellar/pluk scope: it stopped at 0.8.6,
# and a pin it lacks must fail the build rather than silently install a stale
# release from the old package (#27031). cli-pin-bump.sh keeps the pin current.
ARG PLUK_VERSION=0.15.0
COPY src/deploy/pluk/package.json src/deploy/pluk/package-lock.json /opt/hive/npm/pluk/
RUN node /usr/local/share/hive/image-npm-tool.cjs check /opt/hive/npm/pluk PLUK_VERSION && \
    npm ci --ignore-scripts --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/pluk \
    && node /usr/local/share/hive/image-npm-tool.cjs link /opt/hive/npm/pluk "$(npm root -g)" && npm cache clean --force
# Hive-shipped pluk pattern sets for backends the pinned pluk lacks; pluk is
# pointed at this dir with --patterns-dir (see plukPatternsDirFor).
COPY src/deploy/pluk-patterns/ /opt/hive/pluk-patterns/
RUN mkdir -p /var/run/pluk/logs /var/run/pluk/commands && \
    chown dev:node /var/run/pluk/logs /var/run/pluk/commands && \
    chmod 2770 /var/run/pluk/logs /var/run/pluk/commands
# Nous framework: pinned to a specific commit SHA to prevent supply-chain
# injection via a push to the mutable branch ref. Update NOUS_COMMIT
# deliberately when pulling upstream changes, after reviewing the diff at
# that SHA. feat/cli-agent-mode HEAD verified 2026-08-08.
ARG NOUS_COMMIT=8de28905b87474b870c56e1ecbd3c970532683b8
RUN (which git && \
    git clone https://github.com/clubanderson/agentic-strategy-evolution /opt/nous && \
    git -C /opt/nous checkout "${NOUS_COMMIT}" && \
    python3 -m venv /opt/nous/venv && \
    /opt/nous/venv/bin/pip install --no-cache-dir -e /opt/nous 2>&1) || \
    echo "WARN: Nous install failed — run_campaign.py may not work"

# --- LiteLLM proxy (pinned; optional local Anthropic-compat translator) ---
# Used only when governor.litellm.local_proxy is true; the default flow
# forwards to the remote LiteLLM endpoint via the Go inference translator.
# All heavy deps ship manylinux aarch64 wheels, so multi-arch builds work
# without compilation. || echo matches the Nous/Goose optional-layer convention.
ARG LITELLM_VERSION=1.102.1
RUN { (python3 -m venv /opt/litellm/venv && \
    /opt/litellm/venv/bin/pip install --no-cache-dir "litellm[proxy]==${LITELLM_VERSION}" && \
    ln -s /opt/litellm/venv/bin/litellm /usr/local/bin/litellm) || \
    echo "WARN: litellm install failed — local litellm proxy unavailable"; } && \
    mkdir -p /data/litellm

EXPOSE 3001 3002 7681
VOLUME ["/data", "/secrets"]

COPY src/deploy/entrypoint.sh /usr/local/bin/entrypoint.sh

# Pre-create /data/home/ subdirectories with correct ownership so the
# permissions watcher doesn't have to create them at runtime. The final
# whole-/data chown stays soft (|| true) exactly as its own layer was; the
# rest of this RUN is hard-fail like the layers it folds together.
RUN chmod +x /usr/local/bin/entrypoint.sh && \
    mkdir -p /data/home/.copilot /data/home/.cache /data/home/.config /data/home/.local && \
    chown -R dev:node /data/home/ && \
    { chown -R dev:node /data /home/dev 2>/dev/null || true; }

# --- SUID/SGID inventory (#3866, CWE-250/CWE-732) ---
# Strip every setuid/setgid bit in the image except the one su-exec helper the
# launcher needs, and FAIL THE BUILD if the inventory is anything else.
#
# The C6 fix above hardened su-exec to 4750 root:hive-launch so agent UIDs
# cannot exec it. It did not touch what the BASE IMAGE ships. node:26-slim
# (Debian 13) plus the passwd/util-linux packages installed at the top of this
# stage leave eleven setuid/setgid binaries behind, and every one of them is
# world-executable — so reachable by any agent UID (2001+), which is exactly the
# population the su-exec 4750 mode exists to exclude:
#
#   4755 root:root    /usr/bin/{chfn,chsh,gpasswd,mount,newgrp,passwd,su,umount}
#   2755 root:shadow  /usr/bin/{chage,expiry}  /usr/sbin/unix_chkpwd
#
# Nothing in Hive execs any of them. The entrypoint creates the per-agent
# accounts with useradd/groupadd/usermod while it is still root, and every
# privilege hop goes through gosu (as root) or su-exec (as dev) — none of which
# needs a setuid bit on a Debian tool.
#
# They matter because the pod cannot neutralise them the usual way. Setting
# `allowPrivilegeEscalation: false` would set no_new_privs and disable ALL SUID
# binaries — including su-exec, which would break agent launch (see the C6 note
# in src/deploy/k8s/deployment.yaml). So no_new_privs stays off, and a SUID-root
# exec from an agent UID would land in a bounding set that still holds SETUID,
# SETGID and DAC_OVERRIDE: enough to read the MITM CA private key whatever mode
# the 0700 directory #4341 moved it into carries.
#
# Stripping is safe precisely because only NON-root callers need a setuid bit.
# root keeps full use of mount/su/passwd, and the accounts those tools would
# edit are locked system accounts (root's shadow entry is `*`).
#
# This runs LAST, after every apt/npm/pip layer, so a package installed anywhere
# above is covered. The assertion is what makes it durable: a future layer that
# reintroduces a setuid binary fails the build here rather than shipping.
RUN find / -xdev -type f \( -perm -4000 -o -perm -2000 \) \
      ! -path /usr/local/bin/su-exec -print -exec chmod -s '{}' + \
 && remaining="$(find / -xdev -type f \( -perm -4000 -o -perm -2000 \) -printf '%M %u:%g %p\n' | sort)" \
 && if [ "$remaining" != "-rwsr-x--- root:hive-launch /usr/local/bin/su-exec" ]; then \
      echo "FATAL: image SUID/SGID inventory is not the single expected helper." >&2; \
      echo "       want: -rwsr-x--- root:hive-launch /usr/local/bin/su-exec" >&2; \
      echo "       got:" >&2; echo "$remaining" | sed 's/^/         /' >&2; \
      exit 1; \
    fi


# --- Layer 8.26: shared-$HOME state hygiene (umask 007 wrappers) ---
# Agent CLIs rewrite their credential/settings state as mode 600 owned by the
# writing agent (agy: antigravity-cli/*.json + oauth token; claude:
# .credentials.json). With a shared $HOME (/data/home) that breaks every other
# agent on the same provider (EACCES -> login/onboarding screens). Launch
# through wrappers that set umask 007 so shared state stays group-readable.
# See RFC #4665.
#
# muse belongs here for the same reason, and it fails HARDER than the two
# above: muse does not degrade to a login screen, it exits non-zero before
# doing any work at all —
#
#   failed to create session lock directory for session <uuid>:
#   Permission denied (os error 13)
#
# and the agent then crash-loops. Observed on a live spoke where every
# muse-backed agent reported state=running/busy=working while restarting
# hundreds of times, because muse creates its whole state tree
# ($XDG_DATA_HOME/muse: sessions/, runtime/, skills/, plugins/,
# model-catalog/) on first launch and the default umask made those dirs
# group-unwritable. The first agent to start muse then locked out every other
# agent sharing /data/home. umask 007 makes that tree group-writable, so any
# agent in the `node` group can take the next session.
# Test runners such as Stryker use this ps query to find child processes.
RUN for b in agy claude muse; do \
      [ -e "/usr/local/bin/$b" ] || continue; \
      mv "/usr/local/bin/$b" "/usr/local/bin/$b.real"; \
      printf '#!/bin/sh\numask 007\nexec /usr/local/bin/%s.real "$@"\n' "$b" > "/usr/local/bin/$b"; \
      chmod 755 "/usr/local/bin/$b"; \
    done && \
    ps -o pid --no-headers --ppid "$$" >/dev/null \
 && pgrep --version \
 && pkill --version

# The small hive-relays image (src/Dockerfile.relays) the sandbox Job's
# hive-relays init container pulls instead of this multi-GB image (#22883).
# docker.yml publishes it in the same run and passes its digest here, only
# when it is anonymously pullable; any other build leaves it empty and the
# init container keeps using this image (src/crux/kubejob/relays.go).
ARG HIVE_RELAY_IMAGE=""
ENV HIVE_RELAY_IMAGE=${HIVE_RELAY_IMAGE}

ENTRYPOINT ["entrypoint.sh"]
CMD ["--config", "/etc/hive/hive.yaml"]
