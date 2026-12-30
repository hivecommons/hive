# Contribute-App Distribution Roadmap — apptainer/homebrew one-command install

Status: Phase 2 shipped 2026-09-25 · Phase 1 partly shipped (#28217), rest declined 2026-12-29 (#26172) · Phase 3 declined 2026-12-22 (#26086) · Owner: strategist · Refs: #6635, #6641

Issue #6635 (castrojo) proposes collapsing the contribute on-ramp into a single
command:

```bash
brew install hivecommons/hive/contribute
```

An apptainer (LF-donated Singularity) build converts the OCI contributor image
into a self-contained binary shippable through a homebrew tap, working across
macOS, Windows, and Linux. It auto-detects KVM on the host and uses it, falls
back to gVisor when present — a materially better local-confinement story for
a contribution tool than the current flow.

This document places that work on the roadmap: phases, acceptance criteria,
and the upstream-vs-tap-repo ownership split, so each piece lands as a small
reviewable PR instead of one ad-hoc drop. The brew install itself shipped
2026-09-25 (homebrew-hive#1; #6635 and #6641 closed 2026-09-11); this doc now records the shipped outcome and the
declined work (the rest of Phase 1 per #26172, and Phase 3 per #26086); no
phase remains tracked.

## Why this matters

The current contribute flow is four steps (`brew install just gh`, clone,
`just contribute-setup <cli>`, `just contribute-hive`) and requires a full
repo checkout. It is also repeatedly flagged as under-documented — the README
names the commands but never explains what ClankeR does or what the just
targets set up. A one-command install is the single highest-leverage
adoption improvement available, and the KVM/gVisor detection strengthens the
"your credentials never leave your machine" story with actual confinement.

## Ownership split (ratified — Phase 2 shipped on it)

- **Upstream (this repo)** owns: the contributor OCI image
  (`ghcr.io/hivecommons/hive-contributor`, already published multi-arch by
  digest with immutable short-SHA tags plus a `candidate` channel via
  `.github/workflows/docker.yml`), its size/reproducibility improvements, and
  documentation of the install path.
- **Tap repo ([`hivecommons/homebrew-hive`](https://github.com/hivecommons/homebrew-hive))**
  owns: the GitHub Action that runs the apptainer conversion and publishes the
  brew formula. Upstream's only contract is a stable image reference and
  tag/digest discipline — a precondition confirmed satisfied before Phase 2
  published, so no upstream publishing changes were required. Phase 2 was
  tracked there as
  [homebrew-hive#1](https://github.com/hivecommons/homebrew-hive/issues/1)
  (closed 2026-09-25).

## Phases

### Phase 0 — First-run reliability gate (added per #6656)

Distribution amplifies whatever first-run experience exists. Two bugs filed
2026-09-11 show the containerized flow currently fails on the first command
of every task, so the funnel Phase 2 widens would land on a broken first
impression:

- #6654 — the assignment prompt (`src/pkg/dashboard/contribute_select.go:200`)
  emits a `gh repo fork ... --remote=true <dir>` invocation that current `gh`
  rejects (`--remote` invalid with a repository argument, no destination
  positional), and unconditionally assumes a fork is possible even when the
  contributor owns the repo. The documented first step fails 100% of the
  time, and the #2545 workspace-path contract depends on the checkout path it
  drops.
- #6653 — `ghcr.io/hivecommons/hive-contributor:latest` ships no `bwrap` and
  the container blocks unprivileged user namespaces, so codex (the container
  default) burns its first tool call on a sandbox failure and runs with a
  weaker sandbox posture than the launch flags request — undercutting the
  KVM/gVisor confinement story this roadmap claims.

Acceptance (met; all landed before Phase 2 published the formula):
- #6654 fixed: the prompt emits a `gh`-valid clone/fork sequence that lands
  the checkout at the #2545 contract path, with an owner==contributor branch
  path.
- #6653 resolved or explicitly postured: `bwrap` present in the image and the
  userns decision documented, or codex launched with flags matching what the
  container actually provides.
- A first-run smoke test in CI (container up → task assigned → first prompted
  command exits 0), also added to Phase 1 acceptance so the distroless image
  cannot regress it.

**Complete 2026-09-11.** #6654 and #6653 are closed, the sequencing gate
(#6656) and the epic (#6635) closed the same day, and the first-run smoke
surface lives in CI as the `pinned` lane of the backend-smoke workflow
(`.github/workflows/backend-smoke.yml`), which runs the real relay inside
`ghcr.io/hivecommons/hive-contributor:latest` against a fake hub.

Implementation belongs to the bug issues; this phase is a sequencing gate
only.

### Phase 1 — Distroless contribute container

**Dispositioned 2026-12-29 (#26172, maintainer decision: docs only, no image
variants).** Opened 2026-12-22 by the #26086 decision. The rationale stayed
live after the tap shipped: #9151 (closed 2026-09-28) documented the first
`just contribute-tui` run silently pulling the 1.8 GiB hive release image
(`ghcr.io/hivecommons/hive`, the bootstrap image). That pull is not the image
this phase rebuilt; Phase 1 concerned `hive-contributor`, so it does not by
itself remove that pull.

Original plan: distroless base, roughly half current size, chunked for
delta-pull performance, reproducible builds, all in GHA.

**Shipped (#28217).** Smaller updates to download: `src/Dockerfile.contributor`
layers the CLIs by release frequency and drops duplicated binaries and install
caches, and CI records the image size and layers on each build of it.

**Declined.** The distroless base and the roughly-half size target. The
published amd64 image is about 2361 MiB compressed and the base OS is only
about 100 MiB of it; the agent CLIs are nearly all of the rest, so a distroless
base saves little. Reaching half would need per-backend image variants or
dropping backends, and neither is wanted: `hive-contributor` stays one image
and `just contribute-hive` and the tap's digest contract are unchanged.
Reproducible builds and a build cache more durable than Actions cache are not
pursued under this phase; open a new issue if either is wanted on its own.

The acceptance criteria that were written for the distroless rebuild no longer
apply. The Phase 0 first-run smoke test continues to run against
`hive-contributor` as before.

### Phase 2 — Homebrew tap GitHub Action

**Shipped 2026-09-25** (homebrew-hive#1); the epic (#6635) and this roadmap's tracker (#6641)
closed 2026-09-11, and the tap's own Phase 2 tracker
([homebrew-hive#1](https://github.com/hivecommons/homebrew-hive/issues/1))
closed 2026-09-25. The formula installs `hive-contribute`, pinning the
contributor image by digest; the tap repo owns the apptainer conversion and
the release automation that publishes it.

The original plan — the apptainer conversion action in the tap repo,
consuming the image by digest, blocked on Phase 0 completion (#6656) — is
what shipped.

Acceptance (met, except the README item):
- `brew install hivecommons/hive/contribute` produces a working binary on
  macOS and Linux (Windows path documented separately).
- Binary name decided and recorded: `hive-contribute` (open question 1
  below).
- KVM/gVisor detection behavior documented, including the fallback when
  neither is present.
- README "Contribute to a Hive" section updated to lead with the brew
  one-liner; the just-based flow remains documented as the from-source path.
  **Not done:** README.md has no brew line; the install is documented in src/docs/contributor-relay.md#homebrew.

### Phase 3 — Agent-harness integration (omp / pi.dev)

**Declined 2026-12-22 (#26086).** Three months after the tap shipped, this
phase had no named owner, no open tracker, and no merged work, and the #26086
decision took Option B for it: the distribution roadmap's completed scope is
recorded as Phase 2, and this phase is explicitly not pursued. `omp` support
itself is not affected — it is a shipped contributor backend (#6626) and a
hub-agent method; what is declined is only the deeper "hive as a plugin to an
agent harness" integration (caching and throughput). If someone wants to own
that integration, they should open a new issue carrying the design note this
phase's acceptance required (the harness boundary and what hive-side
configuration it reads) rather than reopening this roadmap.

Out of scope for this roadmap: the "review version" castrojo mentions
(requires hive/bluefin syncing) — it should get its own issue when proposed.

## Open questions

1. ~~**Binary name** — `contribute` (as in the formula path), `hive-contribute`,
   or `clanker`?~~ **Answered by the shipped formula:** `hive-contribute`
   (the `contribute-candidate` variant installs `hive-contribute-candidate`).
2. ~~**Tap repo location and ownership** — under `kubestellar` or
   `hivecommons`?~~ **Answered:** `hivecommons`. The tap is
   [`hivecommons/homebrew-hive`](https://github.com/hivecommons/homebrew-hive),
   created 2026-09-11. Hive is a HiveCommons project and its distribution
   artifacts belong in the same org as the image they wrap; routing them
   through `kubestellar` would have split ownership of one install path across
   two orgs mid-migration (see the HiveCommons org migration tracker).
3. ~~**Channel policy** — does the formula track the `candidate` channel or
   only tagged releases?~~ **Answered by the shipped tap:** `contribute`
   tracks the `stable` image channel; `contribute-candidate`, built from the
   `candidate` channel, is labelled as a pre-release and is not the default
   install path.

## Success signals

- Time-to-first-contribution for a new contributor drops from a multi-step
  clone flow to a single install plus one command.
- Contributor relay registrations from hosts without a repo checkout appear
  in hub telemetry.
