# CLI pins and the automated pin bump

Every agent CLI hive drives is baked into the images at a fixed version:

| CLI | Pin (`ARG`) | Source of truth | Verified by |
|---|---|---|---|
| Claude Code | `CLAUDE_CODE_VERSION` | npm `@anthropic-ai/claude-code` | Committed lockfile with integrity pins in `src/deploy/claude-code` and Docker ARG version check |
| Codex | `CODEX_VERSION` | npm `@openai/codex` | Committed lockfile with integrity pins in `src/deploy/codex` and Docker ARG version check |
| Copilot | `COPILOT_VERSION` | npm `@github/copilot` | Committed lockfile with integrity pins in `src/deploy/copilot` and Docker ARG version check |
| pi | `PI_VERSION` (hub), `PI_CODING_AGENT_VERSION` (contributor), and the same version in `src/deploy/pi/package.json` with its `package-lock.json` | npm `@earendil-works/pi-coding-agent` | npm, from the committed lockfile: both images run `npm ci` on `src/deploy/pi`, so pi's dependencies are the recorded ones and a new publish upstream cannot change or break a build ([#27712](https://github.com/hivecommons/hive/issues/27712)). `cli-pin-bump.sh bump pi` moves all four together; after a hand edit, run `npm install --package-lock-only --ignore-scripts` in `src/deploy/pi` |
| Goose | `GOOSE_VERSION`, `GOOSE_SHA256_{AMD64,ARM64}` | GitHub releases `aaif-goose/goose` | SHA-256 per arch |
| Antigravity (agy) | `AGY_VERSION` + `AGY_BUILD`, `AGY_SHA512_*` (hub); `AGY_VERSION=<ver>-<build>`, `AGY_SHA256_*` (contributor) | Google's updater artifact, as tracked by the Homebrew `antigravity-cli` cask | SHA-512 (hub) / SHA-256 (contributor) per arch |
| spektacular | `SPEKTACULAR_VERSION` = `0.35.0`, `SPEKTACULAR_SHA256_{AMD64,ARM64}`; must equal `spektacular.PinnedVersion` | GitHub releases `hivecommons/spektacular` | SHA-256 per arch, from the release `checksums.txt` (manual bump for now; not yet in `cli-pin-bump.sh`). See [the spektacular pin](#the-spektacular-pin) |
| quorum (meetings bundle, not a CLI backend) | `QUORUM_VERSION`, `QUORUM_SHA256`, `QUORUM_DAVEY_VERSION` | GitHub releases `hivecommons/quorum` (`quorum.mjs` asset); `@snazzah/davey` at the version quorum's `package-lock.json` pins | SHA-256 of the single arch-independent bundle from the release `quorum.mjs.sha256`; davey from the committed lockfile in `src/deploy/davey` (see [manual npm pin bumps](#manual-npm-pin-bumps); also add any new non-secret `QUORUM_*` setting to `quorumPodEnvNames` in `src/crux/kubejob/quorumpod.go`, or the Quorum pod will not receive it) |
| Oh My Pi (omp) | `OMP_VERSION`, `OMP_SHA256_*` | GitHub releases `can1357/oh-my-pi` | SHA-256 per arch, cross-checked with `SHA256SUMS.txt` |
| OpenHands CLI (openhands) | `OPENHANDS_VERSION`, `OPENHANDS_SHA256_{AMD64,ARM64}` (contributor only) | GitHub releases `OpenHands/OpenHands-CLI` | SHA-256 per arch, the digests GitHub publishes for the assets (bumped by hand) |
| Muse Code | `MUSE_VERSION`, `MUSE_SHA256_*` | `api.meta.ai/muse-code/channels/muse-stable` and its release manifest | SHA-256 per arch, cross-checked with the manifest |
| bobshell (bob) | `BOBSHELL_VERSION`, `BOBSHELL_SHA256_*` | `bobshell2-version.txt` on IBM COS | SHA-256 of the vendor tarball, cross-checked with the vendor `.tgz.sha256`; registry dependencies pinned by integrity in the committed `src/deploy/bobshell` lockfile |
| gh | `GH_VERSION`, `GH_SHA256_*` (hub only); also `GITHUB_CLI_VERSION` and `GITHUB_CLI_SHA256_{AMD64,ARM64}` in `src/deploy/ci-runners/Dockerfile` | GitHub releases `cli/cli` | SHA-256 per arch, cross-checked with `gh_<v>_checksums.txt` |
| pluk | `PLUK_VERSION` (hub only; the contributor image installs no pluk) | npm `@hivecommons/pluk` | Committed lockfile with integrity pins in `src/deploy/pluk` and Docker ARG version check |
| openspec (optional planning engine) | `OPENSPEC_VERSION` = `2.3.0`, `OPENSPEC_SHA256_{AMD64,ARM64}`; must equal `openspec.PinnedVersion` | GitHub releases `Fission-AI/OpenSpec` | SHA-256 per arch from the release `SHA256SUMS`, checked with `sha256sum -c` before extraction; linux-x64 `2f6a191511e8dab2924a763cf83d4008a427a01b4ae7adc0b512e5e1bfcdfc59`, linux-arm64 `350545f9cdda2a5cccc57f53751ebdc25f7d9b639e22bfea7d549f2286f08551` (the darwin-arm64 digest verified at bump time is `21084a5aa4b82ebc2a828bbebdb9d31272505cdebd96781bdce7c1d3b753ebc9`). Manual bump for now (not yet in `cli-pin-bump.sh`). See [the planning-engine pins](#the-planning-engine-pins) |
| specify (Spec Kit, optional planning engine) | `SPECIFY_CLI_VERSION` = `1.4.9`, `SPECIFY_CLI_SHA256`, `SPECIFY_CLI_WHEEL_DIR`; must equal `speckit.PinnedVersion` | GitHub releases `github/spec-kit`, CLI published as the `specify-cli` wheel on PyPI | PyPI wheel digest, checked with `sha256sum -c` before install; the `specify_cli-1.4.9-py3-none-any.whl` SHA-256 is `7c55e5672dd696f28517c506c893c096ea95642452bc3008b042c1021c37451b`. Manual bump for now (not yet in `cli-pin-bump.sh`). See [the planning-engine pins](#the-planning-engine-pins) |

The pins live in `src/Dockerfile` (hub and spoke image) and
`src/Dockerfile.contributor` (containerized contributors), and the two must
agree: `bin/test_backend_smoke.sh` section A2/A3 fails when the claude or
codex pins differ. Pinning is deliberate ([#2903](https://github.com/hivecommons/hive/issues/2903)):
a floating `@latest` makes builds non-reproducible, and the per-arch digest
makes a tampered download fail the build instead of running.

`bin/hive.sh`'s host auto-install path (`HIVE_AUTO_INSTALL=true`) carries the
same discipline for the CLIs it installs on a host
([#28542](https://github.com/hivecommons/hive/issues/28542)): its
`COPILOT_VERSION`, `CLAUDE_CODE_VERSION` and `LITELLM_VERSION` equal the image
ARGs of the same names (`cli-pin-bump.sh` moves copilot and claude together
with the images, and `bin/test_backend_smoke.sh` section A5 fails on drift),
`GEMINI_CLI_VERSION` is kept by hand because neither image installs a Gemini
CLI, and every npm install runs with `--ignore-scripts` — claude-code's
`install.cjs` is run explicitly afterwards, exactly like Layer 7. The
auto-install also names `@github/copilot`, the package the images pin; the old
`@github/copilot-cli` name was removed from npm, so an install of it can never
succeed.

## The spektacular pin

Each image installs spektacular exactly once, at one version that serves both
of Hive's callers ([#20838](https://github.com/hivecommons/hive/issues/20838);
the images used to install two versions to the same path, so neither image
served both):

- **Runs** (`src/pkg/spektacular`) read `spektacular status <name> --format json`
  and, for a plan without task structure, `spektacular plan file read <name> plan`.
  The per-kind `spec status` / `plan status`, `plan export` and the joined
  `<name>/plan.md` address were removed upstream in 0.25.0.
- **The hub executor** (`src/pkg/dashboard/spek_hub_executor.go`) reads the
  same report in `spekStatus`, and its stage-agent prompt tells the agent to
  check `status <spec-id> --format json` and to address the plan document as
  `plan file ... <name> plan`.
- **Inbox -> RFC** (`src/pkg/inbox/spek.go`) drives `init`, `spec new`,
  `spec goto` and the agent's `spek-new` skill, then `publish`, which arrived
  in 0.30.0.

`0.35.0` is the newest release and serves both. To bump it, change
`SPEKTACULAR_VERSION` and both digests in `src/Dockerfile` and
`src/Dockerfile.contributor`, `PinnedVersion` in
`src/pkg/spektacular/runner.go` and the table row above in one PR, re-record
`src/pkg/spektacular/testdata/status-0.35.0` if the status report changed,
and read the release notes for changes to the commands listed here.
`pkg/spektacular/pin_test.go` fails when a Dockerfile declares the version
more than once, downloads the release more than once, or disagrees with
`PinnedVersion` or this page.

## The planning-engine pins

`spektacular` is the default planning engine, so the images bake it in. The
planning-engine selector lets a run pick `runs.engine: openspec` or
`runs.engine: speckit` instead, and both images ship those two CLIs at the
versions the engines are verified against, so a selection does not probe
"binary not available". Each image installs each engine CLI exactly once, at
one hash-verified version, on PATH under the engine's default binary name.

- **OpenSpec** (`src/pkg/openspec`, `runs.engine: openspec`) is pinned to
  Fission-AI/OpenSpec `2.3.0`. `src/Dockerfile` and
  `src/Dockerfile.contributor` download the glibc `openspec-linux-{x64,arm64}.tar.gz`
  release asset, check it against `OPENSPEC_SHA256_{AMD64,ARM64}` (from the
  release `SHA256SUMS`) before extracting the bare `openspec` executable to
  `/usr/local/bin`, and run `openspec --version`, which must print `2.3.0`.
  The darwin-arm64 digest this page records was recomputed against the
  downloaded tarball at bump time. An operator with a different install can
  still point `runs.openspec.binary` at it.
- **Spec Kit** (`src/pkg/speckit`, `runs.engine: speckit`) is pinned to
  github/spec-kit `1.4.9`, whose `specify` CLI ships as the `specify-cli`
  wheel on PyPI. Both images download that exact wheel
  (`specify_cli-1.4.9-py3-none-any.whl`, py3-none-any, so one digest covers
  both arches), check it against `SPECIFY_CLI_SHA256` before install, and run
  `specify version --json`, which must report `"cli_version": "1.4.9"`. The
  wheel's `Requires-Dist` dependencies are resolved by pip from the wheel
  metadata, like the pyyaml pin; the CLI artifact itself is the pinned,
  hash-checked one. `SPECIFY_CLI_WHEEL_DIR` is the content-addressed PyPI path
  for that file. An operator with a different install can still point
  `runs.speckit.binary` at it.

To bump either, change `PinnedVersion` in the engine package, the `ARG`s (or,
for specify, `SPECIFY_CLI_WHEEL_DIR` too) in both Dockerfiles, the table row
above and this section's digest in one PR, re-record the package's testdata
when the status shape changed, and read the release notes for changes to the
commands each package's runner comment lists. The engines' `pin_test.go`
files fail when this page, a `PinnedVersion` and a Dockerfile `ARG` disagree,
or when a Dockerfile installs the CLI more than once.

## Why a bump workflow

Nothing else moves an `ARG *_VERSION` line. Dependabot does watch the npm trees
in `src/deploy/cline` and `src/deploy/pi`, so one of its PRs can bump the Cline
or pi version there, but it leaves the matching `ARG` alone and the image
build's drift check fails until both agree. Left alone the pins drift until a
user hits a wall,
which is what [#8417](https://github.com/hivecommons/hive/issues/8417) was:
Claude Code 2.1.226 refusing `claude-opus-5-5` six weeks after 2.1.280 shipped.

Letting the CLIs update themselves at runtime is the wrong fix: it undoes the
reproducible, hash-checked build, the update is lost on every container
restart (the CLIs live in the image layer), agents on one hive end up on
different versions, and a TUI change reaches production with no test in
between while hive reads those TUIs (pane scraping, onboarding dialogs,
working-state text). The contributor path already writes
`autoUpdates: false` into `~/.claude.json` for these reasons.

## What `.github/workflows/cli-pin-bump.yml` does

Once a day (`23 5 * * *`) and on `workflow_dispatch`, one job per CLI checks
for a new release. The daily automation opens PRs for **major or minor**
version changes and for patch releases of CLIs marked patch-eligible below.
Other patch-only releases (`X.Y.Z` -> `X.Y.W`, including suffixes such as
prereleases or agy's build id) are treated as current and skipped so routine
patch churn does not create PRs. To force a patch bump, dispatch the workflow
with `include_patch=true` (or run the script with `HIVE_PIN_INCLUDE_PATCH=1`).

For eligible version changes, the job:

1. **Resolve.** `src/scripts/cli-pin-bump.sh bump <cli>` asks the CLI's
   source of truth for the latest release and, for download-verified CLIs,
   downloads every per-arch artifact and recomputes its digest. Where the
   vendor publishes a digest (omp, gh, Muse, bobshell, the agy cask) the
   computed value must match it or the job fails. A digest is never copied
   from a page and never guessed: the script refuses to write anything that is
   not a 64- or 128-hex-character value, and it validates every value before
   the first edit so a Dockerfile is never left half-updated.
2. **Edit.** Update the relevant Dockerfile `ARG` lines. For Claude Code,
   Codex, Copilot, pluk, and Bob, regenerate the manifest and lockfile pair
   under `src/deploy/<tool>/`. Bob's manifest keeps its local tarball reference
   and the lockfile is rebuilt from the SHA-256-verified vendor tarball. For
   pi, update its manifest and lockfile and the exact `ARG` assertion in
   `src/pkg/config/dockerfile_contributor_test.go`. Copilot and Claude Code
   also update the matching host pins in `bin/hive.sh`.
3. **Smoke before the PR exists.** The job builds `src/Dockerfile` for
   linux/amd64 with the new pin and runs `<cli> --version` inside the image
   (for claude also an unauthenticated `claude --help`; for pluk its
   `version` subcommand, since pluk has no `--version` flag). A CLI whose
   install layer or startup path broke never becomes a PR.
4. **Open one PR per CLI** on branch `cli-pin-bump/<cli>` against the base
   branch (the branch the workflow runs from, which is the default branch for
   scheduled runs; the dispatch input `base` picks another). The PR
   body carries the resolved `KEY=VALUE` provenance and the smoke transcript.
   An open PR for the same CLI is refreshed rather than duplicated, and if it
   already carries the same target version the job does nothing.

Labels on a bump PR:

- `security` - admits the PR through the v4 feature-freeze gate
  (`.github/workflows/v4-freeze-gate.yml`), so a CLI fix can still land on a
  frozen line.
- `dependencies`, `no-changelog` - the dependabot convention; a pin bump is
  dependency churn and needs no changelog fragment.
- `needs-human` - added only for a **major** version change. Minor bumps follow
  the repo's normal merge-on-green path; patch bumps are skipped unless an
  operator explicitly forces one, except for patch-eligible CLIs (below).

### Patch policy

Most CLIs ship features on major/minor releases, so patch-only bumps are
skipped. **Claude Code and Copilot are patch-eligible**. Claude Code ships new
models as 2.1.x patches (for example Sonnet 5.5 needs 2.1.284), so skipping
patches left the image unable to launch models Hive lists. Copilot CLI 1.0.104
made managed Fusion launches start on Auto and apply `fusionTier` settings;
the 1.0.88 pin predates that behavior. Since Hive launches Copilot with
`--no-auto-update`, its image pin must move to get those CLI features.
`cli-pin-bump.sh` bumps patch releases of CLIs in
`HIVE_PIN_PATCH_ELIGIBLE` (default `claude copilot gh`; set it to empty to
restore the strict rule). Add a CLI there when it starts shipping Hive-relevant
features in patches.

### Model lists

A pin change can leave Hive's model lists behind. Two layers cover it:

- `src/scripts/check-cli-model-lists.sh` (self-test:
  `test-check-cli-model-lists.sh`) fails when a model listed in
  `src/scripts/cli-model-requirements.txt` (CLI, model id, first version that
  accepts it) is missing from the allowlist of a CLI pinned at or above that
  version, and when the "version pinned ... (X" / "matches codex X" comments in
  `cli_models.go` differ from the Dockerfile pin. Add a requirements line when a
  CLI release introduces a model. The check runs in the workflow's `selftest`
  job on PRs touching the pins or lists, and its output goes in every bump PR.
  It warns instead of failing until the lists are current; set
  `HIVE_MODEL_CHECK_STRICT=1` to make drift fail.
- Each bump PR body carries a checklist for what cannot be automated:
  allowlists/fallbacks, `static/index.html`, and `src/pkg/tokens/pricing.go`.
- For Claude, `.github/workflows/claude-model-freshness.yml` does those edits
  weekly (#18754). It takes the Claude ids on OpenRouter's public catalogue
  that are newer than the lists' newest of the same line (Fable, Opus, Sonnet,
  Haiku; never Mythos, never an id OpenRouter is withdrawing) and probes each
  with the pinned Claude Code, unauthenticated: the CLI prints an
  `unrecognized_model` diagnostic for an id its model table does not know.
  Recognised ids go into `claudePinnedCLIModels`, `claudeStaticModels`,
  `CLAUDE_CLI_MODELS`, `static/index.html`, a requirements line at the pin,
  and a `modelPrices` row from `pricetable --add` (same plausibility rules as
  the price refresh). Everything else is listed under "needs a check" in one
  PR on `bot/claude-model-freshness`, which carries `needs-human`.
- Gemini: `geminiPinnedCLIModels` is kept by hand. Neither `src/Dockerfile`
  nor `src/Dockerfile.contributor` installs a Gemini CLI, so there is no
  pinned binary to check ids against. The weekly
  `static-model-freshness.yml` report still flags drift for it. To act on
  it, install the latest `@google/gemini-cli` with `npm --ignore-scripts`
  and add only ids in its `VALID_GEMINI_MODELS` set
  (`packages/core/src/config/models.ts`, in the bundle's
  `bundle/chunk-*.js`). An id that is on OpenRouter but not in that set
  (gemini-3.6-flash and gemini-3.7-flash at 0.70.0, #19520) is not added.
- Gemini aliases: the dashboard also offers the Gemini CLI's own aliases
  `auto`, `pro`, `flash` and `flash-lite` (`geminiAlwaysIncludeModels`), like
  Claude's `opus`, `sonnet`, `haiku` and `fable`. The CLI defines them, not
  hive: they follow whatever model the installed CLI maps them to, so the
  mapping can change with a CLI update or the account's access. As of
  `@google/gemini-cli-core` 0.70.0 (`dist/src/config/models.js`):
  - `auto` routes each turn between a Pro and a Flash model, so one session
    can use both.
  - `pro` gives `gemini-3-pro-preview` (or `gemini-3.1-pro-preview` behind a
    flag), and `gemini-2.5-pro` without preview access.
  - `flash` depends on the account's preview and latest-Flash access:
    `gemini-3.8-flash` only with latest-Flash access, otherwise
    `gemini-3-flash-preview` with preview access, otherwise
    `gemini-3.5-flash`. It is not always the newest Flash.
  - `flash-lite` gives `gemini-3.1-flash-lite`, or `gemini-3.5-flash-lite`
    with latest access.

  The aliases are never priced. Cost must follow the concrete model the CLI
  used.
- Goose: out of scope. Its models depend on whichever provider an operator
  configures, so there is no single list to keep fresh; the dashboard's ACP
  probe asks the configured provider at run time.
- agy and omp: the running CLI already bounds what a hive can launch, because
  the dashboard asks the local binary at run time (`agy models`,
  `omp models --json`), so neither needs an allowlist. Their static floors
  (`agyStaticModels` in `cli_models_agy.go`, `ompStaticModels` in
  `cli_models_omp.go`, and the matching `AGY_CLI_MODELS` / `OMP_CLI_MODELS`
  in `backends-tokens.js` and `static/index.html`) are **not** refreshed by CI,
  because neither subcommand answers without a login. Checked at agy 1.5.0 and
  omp 18.22.0 (not re-run on each bump) with an empty `HOME` and no credentials:
  `agy models` prints `Please sign in to view available models` and exits 1,
  and `omp models --json` exits 0 with `{"models":[]}`. A key in the
  environment would make omp list that one provider's catalogue, but that is
  not what a signed-in account sees (the omp floor also carries OAuth-only
  providers and a reasoning-effort map), so it is not used as a source. Both
  floors are therefore **a manual capture**: sign in on a machine running the
  pinned binary, run the two commands above, and copy the result into the Go
  and JS lists in the CLI's own order. The agy floor is the 1.6.1 snapshot,
  contributed that way from a signed-in machine
  ([#25375](https://github.com/hivecommons/hive/issues/25375)); the omp floor
  is still waiting for someone to do the same. Neither list is guessed.
- Copilot and codex are tracked under
  [#19028](https://github.com/hivecommons/hive/issues/19028). Copilot has no
  offline gate: with no login, the pinned 1.0.88 answers every
  `copilot --model <id> -p hi` with `Model "<id>" from --model flag is not
  available.`, a listed id and a made-up one alike (checked for #19520). So
  the report's Copilot "newer models" are not added until someone checks
  them with a signed-in pinned CLI.

The PR then runs the normal gates. The docker workflow builds both images for
linux/amd64 and linux/arm64, where every hash-verified layer runs
`sha256sum -c` / `sha512sum -c`; the [backend smoke](backend-smoke.md)'s
pinned lane picks the new CLI up on its next scheduled run.

Credentials: the workflow opens PRs with `GITHUB_TOKEN` under
`pull-requests: write`, the same path `v5-topup.yml` uses, and pushes with
`TOPUP_PUSH_TOKEN` when that optional PAT is set (the bump never touches
`.github/workflows/`, so `GITHUB_TOKEN` can push it too). No new secret.

## Running it by hand

```sh
# what is pinned right now
src/scripts/cli-pin-bump.sh current codex

# resolve the latest release and its digests without editing anything
src/scripts/cli-pin-bump.sh resolve goose

# resolve + edit both Dockerfiles for major/minor changes and patch-eligible
# CLIs; other patch-only changes print CHANGED=false/SKIPPED=patch unless
# HIVE_PIN_INCLUDE_PATCH=1 is set
src/scripts/cli-pin-bump.sh bump claude
```

`resolve` and `bump` need `curl`, `jq` and `sha256sum`/`shasum`; set
`GH_TOKEN` to avoid the anonymous GitHub API rate limit. `apply <cli> <kv>`
edits from a saved `KEY=VALUE` file without network access. After applying
an npm pin, regenerate its lockfile before building. The workflow's
`selftest` job runs `src/scripts/test-cli-pin-bump.sh` to exercise the offline
edit path.

To bump one CLI on demand from the Actions tab, dispatch **CLI pin bump**
with `cli=<name>`; `all` checks every pin. Leave `include_patch=false` for the
normal major/minor-only policy, or set `include_patch=true` to force a
patch-only bump PR.

## Adding a CLI

1. Add version `ARG` lines to the Dockerfiles that install the tool. For a
   direct download, follow an existing verified layer with per-architecture
   digests and `sha256sum -c` before install. For an npm tool, commit
   `src/deploy/<tool>/package.json` with an exact dependency version and its
   generated `package-lock.json`. Copy both into the image, check the locked
   version against the Dockerfile `ARG`, and install with
   `npm ci --ignore-scripts --prefix <install-dir>`.
2. Add a `resolve_<cli>` function and the `apply_cli` / `hub_version_arg`
   cases to `src/scripts/cli-pin-bump.sh`, and a fixture line plus assertions
   to `src/scripts/test-cli-pin-bump.sh`. For an automated npm pin, also
   wire lockfile regeneration and stage both files in the bump workflow.
3. Add the name to the workflow's matrix and dispatch `options`, and to the
   `CLIS` list in the script.

## Manual npm pin bumps

| Dockerfile pin | Lockfile directory |
|---|---|
| `KILO_CLI_VERSION` | `src/deploy/kilo` |
| `COPILOT_SDK_VERSION` | `src/deploy/copilot-sdk` |
| `COPILOT_SDK_V2_VERSION` | `src/deploy/copilot-sdk-v2` |
| `CCUSAGE_VERSION` | `src/deploy/ccusage` |
| `QUORUM_DAVEY_VERSION` | `src/deploy/davey` |
| `PI_KIRO_API_VERSION` | `src/deploy/pi-kiro-api` |
| `WS_VERSION` (contributor and fake hub) | `src/deploy/ws` |

Update every matching Dockerfile `ARG` and the exact dependency version in
the directory's `package.json`. From that directory, run
`npm install --package-lock-only --ignore-scripts --install-strategy=nested --no-audit --no-fund`.
Include `--legacy-peer-deps` for `pi-kiro-api`, as the image does. Commit the
Dockerfile changes, manifest, and lockfile together. For davey, use the
version pinned by the quorum release's lockfile.

## Not covered (yet)

- The workflow does not diff each CLI's full model catalog before and after a
  bump (catalogs baked into binaries cannot be read at build time; see Model
  lists above). The dashboard's live probes (`codex app-server` model/list,
  `agy models`, `omp models --json`) remain the source of truth on a running
  hive; a static-catalog refresh, when one is needed, is a hand edit to
  `codexStaticModels` in `src/pkg/dashboard/cli_models.go` and its
  `static/index.html` mirror.
- No fast lane from a "this model needs version X" runtime error
  ([#8418](https://github.com/hivecommons/hive/issues/8418)) to a dispatch of
  this workflow. Dispatching by hand with `cli=<name>` is the interim path.
- The Copilot CLI and the model-discovery SDKs are **protocol-coupled** and
  the workflow bumps only the CLI. The CLI negotiates a JSON-RPC protocol
  version: 1.0.88 speaks 3, 1.0.118 speaks 4. `@github/copilot-sdk` (legacy,
  pinned as `COPILOT_SDK_VERSION`) speaks 3 only; `@microsoft/copilot-sdk`
  (pinned as `COPILOT_SDK_V2_VERSION`) speaks 4 only. Both are installed so
  `bin/copilot-models.mjs` can pair with whichever CLI the image carries, but
  a Copilot CLI bump that lands in a new protocol no installed SDK speaks
  still degrades model discovery to the HTTP catalog and self-reports
  `model_discovery_degraded` (#21106, caused by #21045). When bumping the
  Copilot CLI, check the protocol version the new CLI reports and bump the
  matching SDK pin in the same PR.
- The Plaud knowledge connector's default MCP command is pinned to
  `npx -y @plaud-ai/mcp@0.3.14` by the `plaudMCPVersion` constant in
  `src/pkg/knowledge/connector/plaud.go` (not a Dockerfile `ARG`: npx fetches
  it at run time). It is bumped by hand; the constant's comment lists the
  steps. See [knowledge-connectors.md](knowledge-connectors.md#plaud-note-pro-voice-notes-type-plaud).
