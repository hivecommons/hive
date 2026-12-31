# Justfile — Hive contributor commands, for ClankeR (the contributor relay)
#
# Install just: brew install just (macOS) or cargo install just
# Usage: just contribute-check claude (optional, read-only preflight) && \
#        just contribute-setup claude && just contribute-hive
#
# Ordering (#2543): contribute-setup runs the backend-CLI preflight FIRST —
# before the GH token is written to disk and before hub registration — so a
# machine that isn't ready fails before it costs a credential write or a
# contributor slot. After hub selection, setup also checks admission before
# writing credentials. `just contribute-check <cli>` runs both checks read-only.

set shell := ["bash", "-euo", "pipefail", "-c"]

# :candidate is the channel this v6 branch publishes (.github/workflows/docker.yml,
# "Channel ownership (#7721)"); v7 owns :edge, which lags v6 between syncs and
# so misses v6 relay fixes (#23985). :latest now follows the v6 :stable digest,
# but v5's docker.yml still writes it until a v5-side change lands (#25245), so
# it can be a v5 build lacking v6 entrypoint features such as the krun VM console
# (#12278, #13248). Pin another tag with HIVE_CONTRIBUTOR_IMAGE.
hive_image := env("HIVE_CONTRIBUTOR_IMAGE", "ghcr.io/hivecommons/hive-contributor:candidate")
# The hosted hub moved to hive.hivecommons.dev on 2026-09-04; the old
# hive.kubestellar.io host answers every path with a 301 to the new one, which
# a WebSocket handshake does not follow and `curl -sf` (no -L) reports as
# unreachable (#7624). The legacy value is still recognised below as "not
# set" so a stale export gets the hive lookup instead of a dead connection.
hive_hub := env("HIVE_HUB", "wss://hive.hivecommons.dev/contribute")
legacy_hive_hub := "wss://hive.kubestellar.io/contribute"
config_dir := env("HIVE_CONTRIBUTOR_CONFIG_DIR", env("HOME") + "/.config/hive")
# Container runtime for containerized mode. Empty = auto-detect (docker, then
# podman — Docker wins on discovery order, not isolation posture; see the
# posture note above the detect logic in contribute-hive, and #2535).
# Set HIVE_CONTAINER_RUNTIME=podman to force rootless podman, or =docker.
container_runtime := env("HIVE_CONTAINER_RUNTIME", "")

# Shared contributor workload ceiling. The container runtime and Kubernetes
# recipes render their native unit spelling from these values so the default
# envelope cannot drift between the two deployment paths.
contributor_memory_limit_gib := "4"
contributor_cpu_limit := "2"

# Show available commands
default:
    @just --list

# Explicitly verifies streaming tool calls against an already-running local
# MLX-LM server, then persists only Pi's mlx provider. Never downloads weights.
[positional-arguments]
contribute-mlx-setup model verify:
    node bin/mlx-backend.js configure "$1" "$2"

# Starts only an explicitly chosen, already-downloaded model on Mac loopback.
[positional-arguments]
contribute-mlx-serve model:
    node bin/mlx-backend.js serve "$1"

# Apple MLX is an inference engine for Pi, not a separate coding CLI.
[positional-arguments]
contribute-mlx mode="docker":
    #!/usr/bin/env bash
    set -euo pipefail
    _MLX_REQUESTED_MODEL="${AGENT_MODEL:-}"
    _MLX_REQUESTED_RUNTIME="${HIVE_CONTAINER_RUNTIME:-}"
    if [[ -f "{{config_dir}}/contributor.env" ]]; then
      source "{{config_dir}}/contributor.env"
    fi
    if [[ -n "$_MLX_REQUESTED_MODEL" ]]; then
      AGENT_MODEL="$_MLX_REQUESTED_MODEL"
    fi
    if [[ -n "$_MLX_REQUESTED_RUNTIME" ]]; then
      HIVE_CONTAINER_RUNTIME="$_MLX_REQUESTED_RUNTIME"
    fi
    if [[ "${AGENT_MODEL:-}" != mlx/* ]]; then
      echo "ERROR: Select your verified MLX model first: export AGENT_MODEL=mlx/<model-id-or-absolute-path>"
      echo "  Setup: just contribute-mlx-setup <model-id-or-absolute-path> --verify-tools"
      exit 1
    fi
    case "$1" in
      docker)
        if [[ "${HIVE_CONTAINER_RUNTIME:-docker}" != "docker" ]]; then
          echo "ERROR: Apple MLX requires Docker Desktop 4.34+ host networking, not Podman machine."
          exit 1
        fi
        export HIVE_CONTAINER_RUNTIME=docker
        ;;
      local) ;;
      *) echo "ERROR: MLX mode must be docker or local; Kubernetes cannot reach Mac loopback."; exit 1 ;;
    esac
    export AGENT_MODEL
    export HIVE_MLX_LAUNCH_MODEL="$AGENT_MODEL"
    just --justfile "{{justfile_directory()}}/Justfile" contribute-hive pi "$1"

# Run the live run-level acceptance test (#8466 layer 2). Requires HIVE_URL and
# HIVE_TOKEN like the rest of src/test, plus HIVE_RUNS_E2E_KEY or
# HIVE_RUNS_E2E_REPO/HIVE_RUNS_E2E_ISSUE for the pinned run/spec issue.
runs-e2e:
    cd src && go test -tags integration ./test -run Runs

# Run the v6 live run-surface acceptance test (#8466 layer 2 v6). Requires the
# same HIVE_URL/HIVE_TOKEN and HIVE_RUNS_E2E_* target variables as runs-e2e.
runs-e2e-v6:
    cd src && go test -tags integration ./test -run RunsE2EV6

[private]
check-version skip="false":
    #!/usr/bin/env bash
    if [[ "{{skip}}" == "true" || "${HIVE_SKIP_VERSION_CHECK:-}" == "true" ]]; then exit 0; fi
    LOCAL=$(git rev-parse --short HEAD 2>/dev/null || echo "unknown")
    # Compare against the checked-out line, not a hard-coded branch: a v5 or
    # v6 checkout at its own tip must not be told to pull v4 (#8071). A
    # detached HEAD has no line to compare against, so it is not checked.
    BRANCH=$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "HEAD")
    if [[ "$BRANCH" == "HEAD" ]]; then echo "✓ Detached HEAD (${LOCAL}); skipping branch freshness check"; exit 0; fi
    git fetch origin "$BRANCH" --quiet 2>/dev/null || true
    REMOTE=$(git rev-parse --short "origin/$BRANCH" 2>/dev/null || echo "unknown")
    if [[ "$LOCAL" != "$REMOTE" && "$REMOTE" != "unknown" ]]; then
      echo "✗ Version check failed (local: ${LOCAL}, latest: ${REMOTE} on ${BRANCH})"
      echo "  Run: git pull origin ${BRANCH}"
      echo "  Or skip: export HIVE_SKIP_VERSION_CHECK=true"
      exit 1
    fi
    echo "✓ Up to date (${LOCAL})"

# Read-only preflight: is this machine ready to contribute? Checks the
# agent backend CLI (the thing most likely to fail) BEFORE any credential is
# written to disk or a contributor slot is registered with the hub. Safe to
# run as many times as you like — it writes no credential; a pass records the
# backend's name in checked-backends so the Hives overlay offers it for relays.
# Usage: just contribute-check claude
[private]
contribute-check-backend backend="claude":
    #!/usr/bin/env bash
    set -euo pipefail
    # config/backends.conf KNOWN_BACKENDS is the single source of truth for the
    # supported set (#13262, #13263); the case below only adds per-CLI probes.
    # shellcheck source=config/backends.conf disable=SC1091
    source "{{justfile_directory()}}/config/backends.conf"
    case " ${KNOWN_BACKENDS} " in
      *" {{backend}} "*) ;;
      *)
        echo "ERROR: Unknown backend '{{backend}}'. Supported: ${KNOWN_BACKENDS// /, }"
        exit 1
        ;;
    esac
    echo "── Preflight: {{backend}} CLI ──"
    # Say which CLI this probes. It is the HOST's copy, which is what local
    # mode runs and what container mode stages a sign-in from — but container
    # mode (the default) executes the copy baked into the contributor image,
    # so a passing host probe does not prove the image ships the CLI (#7661:
    # setup said omp was ready, the container said `omp CLI not found`).
    echo "(host CLI — used by 'just contribute-hive {{backend}} local'; container mode runs the copy inside the image)"
    case "{{backend}}" in
      claude)
        if ! command -v claude &>/dev/null; then
          echo "ERROR: Claude Code not installed. Install: npm i -g @anthropic-ai/claude-code"
          exit 1
        fi
        if claude -p "reply with OK" --max-turns 1 2>/dev/null | grep -qi "ok"; then
          echo "Claude Code authenticated and working."
          echo "  Effort: export AGENT_REASONING_EFFORT=low|medium|high|xhigh|max (unset = Claude Code's default)"
        else
          echo ""
          echo "Claude Code needs authentication."
          echo "Run:  claude"
          echo "Then type /login and follow the prompts."
          echo "Once logged in, exit Claude (Ctrl+C) and re-run this check."
          exit 1
        fi
        ;;
      copilot)
        if command -v copilot &>/dev/null || command -v gh &>/dev/null; then
          echo "Copilot uses your gh auth — already authenticated."
        else
          echo "ERROR: Install copilot: gh extension install github/gh-copilot"
          exit 1
        fi
        ;;
      aider)
        if command -v aider &>/dev/null; then
          echo "aider detected — export the API key for your chosen provider for containerized runs."
        else
          echo "ERROR: aider not found. Install: https://aider.chat/docs/install.html"
          exit 1
        fi
        ;;
      bob)
        if command -v bob &>/dev/null; then
          # Bob's browser SSO flow cannot complete in a container, so the
          # containerized path needs BOB_API_KEY (or BOBSHELL_API_KEY) exported in your shell.
          echo "Bob CLI detected — export BOB_API_KEY for containerized runs."
        else
          echo "ERROR: Bob CLI not found."
          exit 1
        fi
        ;;
      goose)
        if command -v goose &>/dev/null; then
          echo "Goose CLI detected ($(goose --version 2>&1 | head -1))"
          if [[ -z "${GOOSE_PROVIDER:-}" ]]; then
            echo "  TIP: Set GOOSE_PROVIDER and GOOSE_MODEL env vars, or run 'goose configure' first."
            echo "  Example: export GOOSE_PROVIDER=anthropic GOOSE_MODEL=claude-sonnet-4-6"
          else
            echo "  Provider: ${GOOSE_PROVIDER} / Model: ${GOOSE_MODEL:-default}"
          fi
        else
          echo "ERROR: Goose CLI not found. Install: https://github.com/block/goose/releases"
          exit 1
        fi
        ;;
      codex)
        if command -v codex &>/dev/null; then
          CODEX_AUTH_FILE="${CODEX_HOME:-${HOME}/.codex}/auth.json"
          if [[ -n "${CODEX_API_KEY:-}" || -n "${OPENAI_API_KEY:-}" ]]; then
            echo "Codex CLI detected — API-key auth is present in the environment."
          elif [[ -s "$CODEX_AUTH_FILE" ]]; then
            echo "Codex CLI detected — auth file present at ${CODEX_AUTH_FILE}."
          else
            echo "ERROR: Codex CLI detected but ${CODEX_AUTH_FILE} is missing."
            echo "  Run: codex login --device-auth (or export CODEX_API_KEY for API-key mode)."
            exit 1
          fi
        else
          echo "ERROR: Codex CLI not found. Install: npm i -g @openai/codex"
          exit 1
        fi
        ;;
      pi)
        if command -v pi &>/dev/null; then
          echo "Pi CLI detected ($(pi --version 2>&1 | head -1))"
          if [[ -z "${AGENT_MODEL:-}" ]]; then
            echo "ERROR: Pi requires one canonical provider-qualified model."
            echo "  export AGENT_MODEL=anthropic/claude-sonnet-4-6"
            exit 1
          fi
          if ! PI_READINESS=$(node bin/pi-backend.js "${AGENT_MODEL}" 2>&1); then
            echo "ERROR: ${PI_READINESS}"
            exit 1
          fi
          echo "HIVE_BACKEND_READINESS=${PI_READINESS}"
          if [[ "${AGENT_MODEL}" == mlx/* ]]; then
            node bin/mlx-backend.js check "${AGENT_MODEL}"
          fi
          echo "  Credential presence is reported as configured_unverified, never as proof of authentication."
        else
          echo "ERROR: Pi CLI not found. Install: curl -fsSL https://pi.dev/install.sh | sh"
          exit 1
        fi
        ;;
      litellm)
        # LiteLLM: Claude Code pointed at YOUR OWN LiteLLM proxy via
        # ANTHROPIC_BASE_URL. No Anthropic login needed — auth is your
        # proxy's key, exported locally (never stored by this setup).
        if ! command -v claude &>/dev/null; then
          echo "ERROR: LiteLLM mode runs Claude Code against your LiteLLM proxy."
          echo "Install Claude Code first: npm i -g @anthropic-ai/claude-code"
          exit 1
        fi
        if [[ -z "${HIVE_LITELLM_ENDPOINT:-}" ]]; then
          echo "ERROR: HIVE_LITELLM_ENDPOINT not set."
          echo "  export HIVE_LITELLM_ENDPOINT=https://your-litellm-host:4000"
          echo "  export ANTHROPIC_API_KEY=sk-...   # inference key, if required"
          exit 1
        fi
        if [[ -z "${ANTHROPIC_API_KEY:-}" && -z "${ANTHROPIC_AUTH_TOKEN:-}" ]]; then
          echo "NOTE: ANTHROPIC_API_KEY and ANTHROPIC_AUTH_TOKEN not set — assuming your proxy accepts unauthenticated inference."
        fi
        echo "LiteLLM endpoint: ${HIVE_LITELLM_ENDPOINT}"
        echo "  Claude Code will run with ANTHROPIC_BASE_URL=${HIVE_LITELLM_ENDPOINT}"
        echo "  Set the model your proxy serves: export AGENT_MODEL=<model>"
        ;;
      agy)
        if command -v agy &>/dev/null; then
          echo "agy CLI detected ($(agy --version 2>&1 | head -1))"
          echo "  Models: gemini-3.6-flash, claude-sonnet-4-6, gpt-oss-120b, and more"
          echo "  Set model: export AGENT_MODEL=gemini-3.6-flash-high"
          echo "  Effort:    export AGENT_REASONING_EFFORT=low|medium|high (agy needs --effort with --model)"
          # agy has NO OS-level sandbox of its own (config/backends.conf's "no
          # confinement mechanism at all" list) — Container is the only mode
          # with any host boundary, and is now possible: src/Dockerfile.contributor
          # installs the agy binary (#5048; it did not before). agy signs in
          # through an interactive Google OAuth flow with no API-key mode.
          # A host sign-in transfers only when agy wrote a credential FILE
          # under ~/.gemini, and this recipe no longer stages it: a
          # keyring-backed host login (agy logs "authenticated via keyring", no
          # oauth_creds.json / token file) has nothing to transfer, and the
          # host keyring is never mounted (#23921). The supported container
          # sign-in is the interactive one inside the container. The host's
          # agy home is never read (#23818); with HIVE_AGY_PERSIST_AUTH=1 in
          # contributor.env that in-container sign-in is saved under the hive
          # data directory (not mounted into the container) and reused by
          # later bounded runs.
          echo "  Sign in:   inside the CONTAINER when the relay banner appears (attach to the pane)."
          echo "             A host sign-in is never staged; a keyring-backed host login cannot transfer (#23921)."
          echo "  Persist:   set HIVE_AGY_PERSIST_AUTH=1 to reuse that in-container sign-in across bounded runs;"
          echo "             without it, a sign-in lives in the disposable staged home and you sign in again next run."
          echo "  Recommended: run this backend CONTAINERIZED:"
          echo "    just contribute-hive agy"
          echo "  Local mode has no sandbox for agy and REFUSES to launch unless you set"
          echo "  HIVE_AGY_DANGEROUSLY_RUN_UNCONFINED=1, which runs agy directly against your"
          echo "  host filesystem with no boundary at all — not recommended."
        else
          echo "ERROR: agy CLI not found. Install: https://antigravity.google/product/antigravity-cli"
          echo "  Homebrew: brew install --cask antigravity-cli"
          exit 1
        fi
        ;;
      opencode)
        if command -v opencode &>/dev/null; then
          echo "opencode CLI detected ($(opencode --version 2>&1 | head -1))"
          echo "  Provider-agnostic (75+ providers); set model: export AGENT_MODEL=provider/model"
          echo "  Auth: run 'opencode auth login' — credential stored at ~/.local/share/opencode/auth.json"
          echo "  opencode only runs in headless mode: 'opencode run' is its one-shot entry point and"
          echo "  there is no interactive-tmux wiring for it, so contribute-hive selects headless for it."
        else
          echo "ERROR: opencode CLI not found. Install: https://opencode.ai/docs/"
          exit 1
        fi
        ;;
      qwen)
        if command -v qwen &>/dev/null; then
          echo "Qwen Code CLI detected ($(qwen --version 2>&1 | head -1))"
          echo "  Headless only: qwen --approval-mode yolo --model MODEL prompt (positional prompt is one-shot)."
          echo "  Auth: set OPENAI_API_KEY, DASHSCOPE_API_KEY or QWEN_API_KEY, or configure ~/.qwen/settings.json;"
          echo "  an OpenAI-compatible gateway works via --openai-base-url/--openai-api-key."
          echo "  qwen has no sandbox hive can claim: an invalid --sandbox value still exits 0 in 0.30.0, so"
          echo "  local mode refuses to launch without HIVE_QWEN_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: qwen CLI not found. Install: npm install -g @qwen-code/qwen-code"
          exit 1
        fi
        ;;
      crush)
        if command -v crush &>/dev/null; then
          echo "Crush CLI detected ($(crush --version 2>&1 | head -1))"
          echo "  Headless only: crush run -y --model provider/model prompt"
          echo "  Auth: configure a provider once interactively (config at ~/.config/crush/crush.json,"
          echo "  see 'crush dirs') or set a provider key such as ANTHROPIC_API_KEY or OPENAI_API_KEY."
          echo "  crush -y blocks dangerous commands by vendor patterns hive cannot verify, so local"
          echo "  mode refuses to launch without HIVE_CRUSH_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: crush CLI not found. Install: https://github.com/charmbracelet/crush/releases"
          exit 1
        fi
        ;;
      droid)
        if command -v droid &>/dev/null; then
          echo "Factory Droid CLI detected ($(droid --version 2>&1 | head -1))"
          echo "  Headless only: droid exec --auto high --model MODEL prompt (exec is its non-interactive mode)."
          echo "  Auth: export FACTORY_API_KEY=... (a browser /login on the host is the other path)."
          echo "  droid --auto is an autonomy level, not a sandbox, and --skip-permissions-unsafe is never wired;"
          echo "  local mode refuses to launch without HIVE_DROID_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: droid CLI not found. Install: npm install -g @factory/cli"
          exit 1
        fi
        ;;
      codewhale)
        if command -v codewhale &>/dev/null; then
          echo "CodeWhale CLI detected ($(codewhale --version 2>&1 | head -1))"
          echo "  Headless only: codewhale exec --auto --model provider/model prompt"
          echo "  Auth: set the provider key (default provider deepseek: DEEPSEEK_API_KEY) or run 'codewhale auth set'."
          echo "  exec --auto grants Full Access with no shell sandbox, so local mode refuses without"
          echo "  HIVE_CODEWHALE_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: codewhale CLI not found. Install: npm install -g codewhale"
          exit 1
        fi
        ;;
      kiro)
        if command -v kiro-cli &>/dev/null; then
          echo "Kiro CLI detected ($(kiro-cli --version 2>&1 | head -1))"
          echo "  Headless only: kiro-cli chat --no-interactive --agent-engine v3 --trust-all-tools --model MODEL prompt"
          echo "  Auth: export KIRO_API_KEY=... or sign in with 'kiro-cli login' (browser OAuth or device flow)."
          echo "  --trust-all-tools lets the model run any tool without confirmation and is not a boundary;"
          echo "  local mode refuses to launch without HIVE_KIRO_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: kiro-cli CLI not found. Install: https://kiro.dev/docs/cli/"
          exit 1
        fi
        ;;
      grok)
        if command -v grok &>/dev/null; then
          echo "Grok Build CLI detected ($(grok --version 2>&1 | head -1))"
          echo "  Headless only: grok --permission-mode bypassPermissions --model MODEL -p prompt"
          echo "  Auth: export XAI_API_KEY=... or run 'grok login' (device-code flow works headless)."
          echo "  Note: an org policy can refuse headless or always-approve runs regardless of local flags."
          echo "  Local mode refuses to launch without HIVE_GROK_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: grok CLI not found. Install: https://x.ai/cli/install.sh"
          exit 1
        fi
        ;;
      hermes)
        if command -v hermes &>/dev/null; then
          echo "Hermes Agent CLI detected ($(hermes --version 2>&1 | head -1))"
          echo "  Headless only: hermes --yolo --model MODEL -z prompt (one-shot mode; approvals auto-bypassed in -z)."
          echo "  Auth: set a provider key (OPENROUTER_API_KEY, OPENAI_API_KEY, ANTHROPIC_API_KEY, ...) or configure ~/.hermes."
          echo "  There is no confined one-shot posture to wire, so local mode refuses without"
          echo "  HIVE_HERMES_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: hermes CLI not found. Install: pip install hermes-agent"
          exit 1
        fi
        ;;
      openclaw)
        if command -v openclaw &>/dev/null; then
          echo "OpenClaw CLI detected ($(openclaw --version 2>&1 | head -1))"
          echo "  Headless only: openclaw agent exec --config-override '{\"tools\":{\"exec\":{\"mode\":\"full\"}}}' --model MODEL prompt"
          echo "  (isolated headless turn; the overlay sets the per-run exec posture and the CLI validates it)."
          echo "  Auth: ambient stored credentials or a provider key in the environment (OPENAI_API_KEY, ANTHROPIC_API_KEY, ...);"
          echo "  the overlay cannot be combined with --auth-env-only, so hive never pins credentials to the environment."
          echo "  Host approvals in ~/.openclaw/state/openclaw.sqlite can narrow, never widen, the per-run posture."
          echo "  The overlay is approval policy, not a sandbox: local mode refuses without"
          echo "  HIVE_OPENCLAW_DANGEROUSLY_RUN_UNCONFINED=1."
        else
          echo "ERROR: openclaw CLI not found. Install: npm install -g openclaw"
          exit 1
        fi
        ;;
      kilo)
        if command -v kilo &>/dev/null; then
          echo "Kilo CLI detected ($(kilo --version 2>&1 | head -1))"
          echo "  Headless only: kilo run <prompt> --model provider/model --format json --auto"
          echo "  Set KILO_AUTH_CONTENT or KILO_API_KEY (optionally KILO_ORG_ID); do not mount Kilo config."
        else
          echo "ERROR: kilo CLI not found. Install @kilocode/cli: https://kilo.ai/docs/code-with-ai/platforms/cli"
          exit 1
        fi
        ;;
      openhands)
        if command -v openhands &>/dev/null; then
          echo "OpenHands CLI detected ($(openhands --version 2>&1 | head -1))"
          echo "  Headless only: openhands --headless -t \"<prompt>\" --always-approve --override-with-envs"
          echo "  Model:  export AGENT_MODEL=provider/model (any litellm model id; forwarded as LLM_MODEL)"
          echo "  Auth:   export LLM_API_KEY=... (and LLM_BASE_URL for an OpenAI-compatible gateway),"
          echo "          or run 'openhands' once interactively (credential stored at ~/.openhands/agent_settings.json)"
          echo "  openhands has NO sandbox on this path (its Docker sandbox exists only behind 'openhands serve');"
          echo "  local mode refuses to launch without HIVE_OPENHANDS_DANGEROUSLY_RUN_UNCONFINED=1."
          echo "  Note: container mode uses the openhands in the contributor image, not this one."
          if [[ -z "${LLM_API_KEY:-}" && ! -s "${OPENHANDS_PERSISTENCE_DIR:-$HOME/.openhands}/agent_settings.json" ]]; then
            echo "  WARNING: no LLM_API_KEY and no ~/.openhands/agent_settings.json — openhands will fail at task time."
          fi
        else
          echo "ERROR: openhands CLI not found. Install: uv tool install openhands --python 3.12 (https://docs.openhands.dev/openhands/usage/cli/installation)"
          exit 1
        fi
        ;;
      muse)
        if command -v muse &>/dev/null; then
          echo "Muse Code CLI detected ($(muse --version 2>&1 | head -1))"
          echo "  Headless only: muse exec \"<prompt>\" --approval-mode never --user-input-auto-resolve"
          echo "  Model:  export AGENT_MODEL=<id from GET https://api.meta.ai/v1/models>"
          echo "          Query it from the machine that runs muse — the catalog is caller-dependent."
          echo "  Effort: export AGENT_REASONING_EFFORT=none|minimal|low|medium|high|xhigh|max|ultra"
          echo "  Auth:   export META_API_KEY=..., or run 'muse login' / 'muse auth set --api-key-stdin'"
          echo "          (credential stored at ~/.config/muse/auth.json; META_API_KEY takes priority)"
          echo "  muse keeps its OWN OS sandbox on (bubblewrap/seccomp on Linux, seatbelt on macOS);"
          echo "  local mode narrows it further rather than refusing to launch."
          if [[ -z "${META_API_KEY:-}" && ! -s "${HOME}/.config/muse/auth.json" ]]; then
            echo "  WARNING: no META_API_KEY and no ~/.config/muse/auth.json — muse will exit 1 at task time."
          fi
        else
          echo "ERROR: muse CLI not found. Install: curl -fsSL https://dev.meta.ai/install.sh | bash"
          exit 1
        fi
        ;;
      cline)
        echo "Cline requires cline@3.0.77 and a current crux exposing cline-turn."
        echo "Run cline auth with a dedicated API-key provider, then export AGENT_MODEL=provider/model."
        "${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --check
        ;;
      omp)
        if command -v omp &>/dev/null; then
          echo "OMP CLI detected ($(omp --version 2>&1 | head -1))"
          echo "  Set model: export AGENT_MODEL=provider/model"
          echo "  Sign in on this host (run: omp, complete its provider setup, quit) — container mode"
          echo "  stages that sign-in from ~/.omp/agent (#7678); a provider API key in the environment"
          echo "  (ANTHROPIC_API_KEY, OPENAI_API_KEY, …) is forwarded as well."
          echo "  OMP is interactive-only; Hive does not claim a generic authentication probe or headless mode."
          # Say what container mode will actually stage — which providers are
          # signed in on this host and which of them the selection keeps — so
          # a missing sign-in is caught here, not discovered as the setup
          # wizard inside a container whose relay is waiting at it (#7678).
          # Provider NAMES only; credential values are never read out.
          node bin/omp-backend.js --describe "${HOME}/.omp" "${AGENT_MODEL:-}" | sed 's/^/  /'
        else
          echo "ERROR: OMP CLI not found. Install: https://github.com/can1357/oh-my-pi"
          exit 1
        fi
        ;;
      omnigent)
        if command -v omnigent &>/dev/null; then
          echo "Omnigent CLI detected ($(omnigent --version 2>&1 | head -1))"
          echo "  Meta-harness for Claude Code, Codex, Cursor, Pi, and custom agents."
          echo "  Auth: export ANTHROPIC_API_KEY=..., OPENAI_API_KEY=..., or GEMINI_API_KEY=..."
          echo "        (persisted ~/.omnigent/auth_tokens.json / config.yaml credentials are staged too)"
          echo "  Hive launches 'omnigent run --server local': a remote server default from"
          echo "  'omnigent login <url>' is NOT honoured — remote-server mode is unsupported."
          echo "  omnigent has NO OS sandbox on the local CLI path; local mode refuses to launch without"
          echo "  HIVE_OMNIGENT_DANGEROUSLY_RUN_UNCONFINED=1."
          if [[ -z "${ANTHROPIC_API_KEY:-}" && -z "${OPENAI_API_KEY:-}" && -z "${GEMINI_API_KEY:-}" && -z "${DATABRICKS_TOKEN:-}" && -z "${OMNIGENT_API_KEY:-}" && ! -s "$HOME/.omnigent/auth_tokens.json" && ! -s "$HOME/.omnigent/config.yaml" && ! -s "$HOME/.databrickscfg" ]]; then
            echo "  WARNING: no provider API key and no ~/.omnigent credentials found — omnigent may fail at task time."
          fi
        else
          echo "ERROR: omnigent CLI not found. Install: https://github.com/omnigent-ai/omnigent"
          exit 1
        fi
        ;;
      fakeclaude)
        # The fake-hub fixture CLI (#24541): not a real vendor CLI and never
        # installed system-wide. A checkout has it at bin/fakehub/fake-claude;
        # the hive-fakehub image ships it at /usr/local/bin. The probe accepts
        # either so `just contribute-check fakeclaude` works from both.
        if command -v fake-claude &>/dev/null; then
          echo "fake-claude fixture CLI detected ($(command -v fake-claude))."
          echo "  No credential needed: it is the fake AI tool of the fake-hub fixture."
          echo "  Point the relay at a fake hub (see src/docs/fakehub-fixture.md), never at a real hive."
        elif [[ -x "{{justfile_directory()}}/bin/fakehub/fake-claude" ]]; then
          echo "fake-claude fixture CLI found in this checkout (bin/fakehub/fake-claude)."
          echo "  Put bin/fakehub on PATH to run the relay with AGENT_BACKEND=fakeclaude."
          echo "  No credential needed: it is the fake AI tool of the fake-hub fixture."
        else
          echo "ERROR: fake-claude not found (expected bin/fakehub/fake-claude in a checkout, or /usr/local/bin/fake-claude in the hive-fakehub image)."
          exit 1
        fi
        ;;
      *)
        echo "ERROR: Unknown backend '{{backend}}'. Supported: ${KNOWN_BACKENDS// /, }"
        exit 1
        ;;
    esac
    echo "✓ {{backend}} preflight passed."
    # #24315: relays may only use a backend that passed here. A name only.
    # Recording it is not part of the check: a failed write warns and the
    # preflight still passes, but the failure is never silent.
    _CHECKED="{{config_dir}}/checked-backends"
    if ! grep -qxF "{{backend}}" "$_CHECKED" 2>/dev/null; then
      if ! { mkdir -p -m 700 "{{config_dir}}" && printf '%s\n' "{{backend}}" >> "$_CHECKED"; } 2>/dev/null; then
        echo "⚠ could not record {{backend}} in ${_CHECKED}; the Hives overlay will not offer it for relays." >&2
      fi
    fi

# Read-only preflight: check the backend CLI and the selected hive's admission
# policy without writing a credential or registering with the hub.
# Usage: just contribute-check claude
contribute-check backend="claude": (contribute-check-backend backend)
    #!/usr/bin/env bash
    set -euo pipefail
    _EXPLICIT_HUB="${HIVE_HUB:-}"
    _REQUESTED_MODEL="${AGENT_MODEL:-}"
    _REQUESTED_EFFORT="${AGENT_REASONING_EFFORT:-}"
    if [[ -f "{{config_dir}}/contributor.env" ]]; then
      set -a
      source "{{config_dir}}/contributor.env"
      set +a
    fi
    # The saved registration token belongs to the saved hive: never send it to
    # a different one named with HIVE_HUB.
    if [[ -n "$_EXPLICIT_HUB" && "$_EXPLICIT_HUB" != "${HIVE_HUB:-}" ]]; then
      export HIVE_REGISTRATION_TOKEN=""
    fi
    if command -v node >/dev/null 2>&1; then
      HIVE_HUB="${_EXPLICIT_HUB:-${HIVE_HUB:-{{hive_hub}}}}" AGENT_BACKEND="{{backend}}" \
        AGENT_MODEL="${_REQUESTED_MODEL:-${AGENT_MODEL:-}}" \
        AGENT_REASONING_EFFORT="${_REQUESTED_EFFORT:-${AGENT_REASONING_EFFORT:-}}" \
        node "{{justfile_directory()}}/bin/contributor-relay.js" --check-admission
    else
      echo "NOTE: Node.js is not installed; hive admission will be checked inside the contributor container." >&2
    fi
    echo ""
    echo "✓ Machine looks ready for 'just contribute-setup {{backend}}'."

# End-to-end smoke of the contributor backend integration: the real relay
# against a fake hub, and — where a CLI + credential exist locally — the real
# backend on a one-line task. Keyless machines still run the drift checks and
# the stub wire-contract scenarios; live scenarios skip cleanly. The scheduled
# lane (.github/workflows/backend-smoke.yml) runs the same suite with skips
# escalated to failures.
# Usage: just backend-smoke            (or: just backend-smoke claude)
backend-smoke backends="claude codex":
    HIVE_SMOKE_BACKENDS="{{backends}}" bash bin/test_backend_smoke.sh

# Contract tests for the pre-kick issue classifier (bin/issue-classifier.sh):
# tiers, model recommendations, trackers, lanes and clustering, run against a
# path-rewritten copy in a temp dir — hermetic, no /var/run or /etc/hive.
# Wire this into .github/workflows/v2-ci.yml next to test_enumerate_actionable.sh
# so it runs in CI too (tracked in the issue that introduced the suite).
test-issue-classifier:
    bash bin/test_issue_classifier.sh

# Contract tests for the agent PR-request wrapper (bin/hive-open-pr.sh):
# flag parsing, empty-body refusal, body sourcing, --issues normalization,
# request JSON structure and the python3-less fallback escaper — hermetic via
# HIVE_OPEN_PR_REQ_DIR and a throwaway git repo.
# Wired into .github/workflows/v2-ci.yml next to test_hive_open_issue.sh.
test-hive-open-pr:
    bash bin/test_hive_open_pr.sh

# One-time setup: register with hub + authenticate GitHub + authenticate CLI
# Ordering note (#2543): the backend-readiness preflight runs FIRST, before
# any credential is written to disk or a contributor slot is registered —
# so a machine that isn't ready fails before it costs a GH token write or a
# hub registration. check-version still gates everything (it already did).
contribute-setup backend="claude": check-version (contribute-check-backend backend)
    #!/usr/bin/env bash
    set -euo pipefail
    if [[ "{{hive_hub}}" == "wss://hive.hivecommons.dev/contribute" || "{{hive_hub}}" == "{{legacy_hive_hub}}" ]]; then
      # Origin of the registry this recipe queries. A tunnel URL from the
      # registry is only trusted when it is on this same origin, so a hub with a
      # non-default HIVE_HUB_PUBLIC_URL can set HIVE_REGISTRY_ORIGIN to match.
      _REGISTRY_ORIGIN="${HIVE_REGISTRY_ORIGIN:-https://hive.hivecommons.dev}"
      _REGISTRY_ORIGIN="${_REGISTRY_ORIGIN%/}"
      echo "HIVE_HUB not set — looking up your hives..."
      echo ""
      _TOKEN=$(gh auth token 2>/dev/null || echo "")
      HIVE_LIST=""
      if [[ -n "$_TOKEN" ]]; then
        MY_HIVES=$(curl -sf -H "Authorization: Bearer ${_TOKEN}" "${_REGISTRY_ORIGIN}/api/saas/my-hives" 2>/dev/null || echo "")
        if [[ -n "$MY_HIVES" ]]; then
          # /api/saas/my-hives answers with "hives": null for an account that
          # owns no SaaS-hosted hive — the normal case for a contributor who
          # only lends their CLI to someone else's hive. The old filter treated
          # that as "try something else" via `// .[]`, which iterates every
          # TOP-LEVEL KEY of the response (alerts, channel_targets, …) and then
          # interpolates .name over values that are arrays. jq exits 5 on that,
          # and because the recipe runs under `set -euo pipefail` the whole
          # setup died with a bare "recipe failed with exit code 5" — never
          # reaching the public-registry fallback directly below, which would
          # have listed the hives fine.
          #
          # So: iterate .hives ONLY when it really is an array of objects, and
          # never let jq's exit status abort the lookup. An empty result here
          # is a valid answer that means "fall through to the registry".
          HIVE_LIST=$(echo "$MY_HIVES" | jq -r '(.hives // empty) | select(type == "array") | .[] | select(type == "object") | "\(.id)|\(.name // .project_name // .id)"' 2>/dev/null || true)
          HIVES_JSON="$MY_HIVES"
        fi
      fi
      if [[ -z "$HIVE_LIST" ]]; then
        HIVES_JSON=$(curl -sf "${_REGISTRY_ORIGIN}/api/registry" 2>/dev/null) || {
          echo "ERROR: Could not reach ${_REGISTRY_ORIGIN}"
          echo "Set HIVE_HUB manually: export HIVE_HUB=wss://<hive>/contribute"
          exit 1
        }
        # Same guards as above: a registry whose shape drifts must degrade to
        # "no hives listed" with an actionable message, not kill the recipe.
        HIVE_LIST=$(echo "$HIVES_JSON" | jq -r '(.hives // empty) | select(type == "array") | .[] | select(type == "object" and .online == true) | "\(.id)|\(.name // .id)"' 2>/dev/null || true)
      fi
      if [[ -z "$HIVE_LIST" ]]; then
        echo "No hives available. Check ${_REGISTRY_ORIGIN}"
        echo "Or set the hub directly: export HIVE_HUB=wss://<hive>/contribute"
        exit 1
      fi
      echo "Your hives:"
      echo ""
      i=1
      declare -a HIVE_IDS
      while IFS='|' read -r hid hname; do
        HIVE_IDS+=("$hid")
        printf "  %d) %s (%s)\n" "$i" "$hname" "$hid"
        i=$((i+1))
      done <<< "$HIVE_LIST"
      echo ""
      read -p "Select a hive [1-$((i-1))]: " CHOICE
      if [[ -z "$CHOICE" || "$CHOICE" -lt 1 || "$CHOICE" -gt $((i-1)) ]] 2>/dev/null; then
        echo "Invalid selection."
        exit 1
      fi
      SELECTED="${HIVE_IDS[$((CHOICE-1))]}"
      # Prefer the registry entry's dashboardUrl regardless of id shape: for
      # hosted-* (e.g. LKE slot) hives, <id>.hive.hivecommons.dev serves an
      # HTML error page on the contributor API/WS paths, while dashboardUrl
      # serves them correctly. Fall back to the derived <id> host only when
      # the registry has no dashboardUrl for this entry.
      DASH_URL=$(echo "$HIVES_JSON" | jq -r --arg id "$SELECTED" '.hives[] | select(.id==$id) | .dashboardUrl' 2>/dev/null || echo "")
      TUNNEL_URL=$(echo "$HIVES_JSON" | jq -r --arg id "$SELECTED" '.hives[] | select(.id==$id) | .tunnelContributeUrl // empty' 2>/dev/null || echo "")
      # Only accept a hub-derived tunnel URL on the registry's own origin.
      TUNNEL_REPORTED=$(echo "$HIVES_JSON" | jq -r --arg id "$SELECTED" '.hives[] | select(.id==$id) | .hubTunnel != null' 2>/dev/null || echo "false")
      if [[ "$SELECTED" == byo-* && "$TUNNEL_URL" == "${_REGISTRY_ORIGIN}/h/${SELECTED}/contribute" ]]; then
        # The offer follows the hub's public origin, which may be plain http
        # for a private hub; the relay only accepts ws/wss.
        TUNNEL_URL=$(echo "$TUNNEL_URL" | sed 's|^http://|ws://|;s|^https://|wss://|')
        export HIVE_HUB="$TUNNEL_URL"
      elif [[ "$SELECTED" == byo-* && -n "$TUNNEL_URL" ]]; then
        echo "ERROR: This hive's tunnel offer does not match the registry origin and selected hive."
        echo "Expected: ${_REGISTRY_ORIGIN}/h/${SELECTED}/contribute"
        echo "Got:      ${TUNNEL_URL}"
        echo "If the hub's public URL differs, run: export HIVE_REGISTRY_ORIGIN=https://<hub>"
        exit 1
      elif [[ "$SELECTED" == byo-* && "$TUNNEL_REPORTED" == "true" && ( -z "$DASH_URL" || "$DASH_URL" == "null" ) ]]; then
        echo "ERROR: This hive's tunnel is unreachable. Try again after it reconnects."
        exit 1
      elif [[ -n "$DASH_URL" && "$DASH_URL" != "null" ]]; then
        DASH_URL=$(echo "$DASH_URL" | sed 's|^http://|ws://|;s|^https://|wss://|')
        export HIVE_HUB="${DASH_URL}/contribute"
      else
        export HIVE_HUB="wss://${SELECTED}.hive.hivecommons.dev/contribute"
      fi
      echo ""
      echo "Selected: ${HIVE_HUB}"
      echo "TIP: Next time, run: export HIVE_HUB=${HIVE_HUB}"
      echo ""
    fi
    _HUB="${HIVE_HUB:-{{hive_hub}}}"
    if command -v node >/dev/null 2>&1; then
      # Only a warning here: a model exception can be granted only to someone
      # who has registered. Starting the contributor checks again and stops.
      HIVE_HUB="$_HUB" HIVE_REGISTRATION_TOKEN="" AGENT_BACKEND="{{backend}}" \
        node "{{justfile_directory()}}/bin/contributor-relay.js" --check-admission \
        || echo "NOTE: Setup will continue, but change the model or effort, or ask a maintainer for an exception, before you start the contributor." >&2
    else
      echo "NOTE: Node.js is not installed; hive admission will be checked inside the contributor container." >&2
    fi
    mkdir -p "{{config_dir}}"
    echo "=== Hive Contributor Setup (ClankeR) ==="
    echo "✓ Preflight passed — {{backend}} CLI is ready. Proceeding to credential + registration."
    echo ""

    # ── Step 1: GitHub authentication ──
    echo "── Step 1/2: GitHub Authentication ──"
    if ! command -v gh &>/dev/null; then
      echo "ERROR: gh CLI not found. Install: brew install gh"
      exit 1
    fi
    if gh auth status &>/dev/null; then
      GH_USER=$(gh api user --jq '.login' 2>/dev/null || echo "")
      echo "Already authenticated as: ${GH_USER}"
      # hivecommons/hive#23930: without the workflow scope GitHub refuses to
      # push a branch, or sync a fork, that carries upstream workflow changes.
      GH_SCOPES=$(gh api -i user 2>/dev/null | tr -d '\r' | sed -n 's/^[Xx]-[Oo][Aa]uth-[Ss]copes: *//p')
      if [[ -n "$GH_SCOPES" && ",${GH_SCOPES// /}," != *",workflow,"* ]]; then
        echo "WARNING: your GitHub token has no 'workflow' scope. When upstream changes a"
        echo "         file in .github/workflows/, GitHub refuses to sync your fork or push"
        echo "         your branch, and those tasks fail. Add it with:"
        echo "           gh auth refresh -h github.com -s workflow"
      fi
    else
      echo "Logging into GitHub..."
      gh auth login --web --scopes "repo,read:org,workflow"
      GH_USER=$(gh api user --jq '.login' 2>/dev/null || echo "")
      echo "Authenticated as: ${GH_USER}"
    fi
    # hivecommons/hive#18238: the agent can read this token. A fine-grained
    # token cannot open pull requests upstream, so it is not recommended
    # (hivecommons/hive#19145).
    echo "NOTE: the agent you run for the hive can read this GitHub token. A classic"
    echo "      token with the 'repo' scope can push to EVERY repository you can write to."
    echo "      Do not swap it for a fine-grained token: one cannot open pull requests on"
    echo "      the upstream repositories, so every task would fail. Narrowing this token"
    echo "      is tracked in hivecommons/hive#19145."
    GH_TOKEN=$(gh auth token 2>/dev/null || echo "")
    if [[ -n "$GH_TOKEN" ]]; then
      echo "GH_TOKEN=${GH_TOKEN}" > "{{config_dir}}/gh-auth.env"
      chmod 600 "{{config_dir}}/gh-auth.env"
    fi
    echo ""

    # ── Step 2: Register with hive hub ──
    echo "── Step 2/2: Hive Registration ──"
    HUB_HTTP=$(echo "$_HUB" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
    # SECURITY (H7 / CWE-522): Do NOT forward the contributor's GitHub PAT
    # (gh auth token) to the hub. HUB_HTTP is derived from a registry entry's
    # dashboardUrl, so a malicious/poisoned registry could harvest the token.
    # The register endpoint identifies the contributor by github_username only
    # and ignores any Authorization header, so no bearer token is sent here.
    RESPONSE=$(curl -sf --max-time 15 -X POST "${HUB_HTTP}/api/contribute/register" \
      -H "Content-Type: application/json" \
      -d "{\"github_username\": \"${GH_USER}\", \"client\": {\"name\": \"contribute-setup\"}}" 2>/dev/null) || {
        echo "ERROR: Registration failed. Is the hub running at ${HUB_HTTP}?"
        echo "  Check: curl -sf ${HUB_HTTP}/api/contribute/status"
        exit 1
    }
    if ! echo "$RESPONSE" | jq empty 2>/dev/null; then
      echo "ERROR: Hub returned invalid response: ${RESPONSE:0:200}"
      exit 1
    fi
    TOKEN=$(echo "$RESPONSE" | jq -r '.registration_token')
    CID=$(echo "$RESPONSE" | jq -r '.contributor_id')
    MSG=$(echo "$RESPONSE" | jq -r '.message')
    if [[ -z "$TOKEN" || "$TOKEN" == "null" ]]; then
      if echo "$MSG" | grep -qi "already registered"; then
        if [[ -f "{{config_dir}}/contributor.env" ]]; then
          source "{{config_dir}}/contributor.env"
          echo "Already registered — ${GH_USER} (${CONTRIBUTOR_ID:-unknown})"
        else
          # THE "SAME IDENTITY, NEW MACHINE" DEAD END (#4408). /api/contribute/
          # register is unauthenticated, so it correctly refuses to hand back an
          # existing contributor's token — otherwise POSTing any known username
          # would be an account-takeover primitive. That refusal is right; what
          # was missing is what to do next. This used to be a bare
          # "Already registered but no local config found." and exit 1, with no
          # supported path named here or in the docs.
          echo "ERROR: ${GH_USER} is already registered on ${HUB_HTTP}, and this"
          echo "       machine has no {{config_dir}}/contributor.env to reuse."
          echo ""
          echo "That is expected: register is unauthenticated, so it will never"
          echo "hand an existing contributor's token to whoever asks. You are"
          echo "moving an identity, not creating one. Two supported ways forward:"
          echo ""
          echo "  1. KEEP the credential — copy it from the old machine:"
          echo "       scp old-machine:{{config_dir}}/contributor.env {{config_dir}}/"
          echo "       scp old-machine:{{config_dir}}/gh-auth.env      {{config_dir}}/"
          echo "       chmod 600 {{config_dir}}/contributor.env {{config_dir}}/gh-auth.env"
          echo "     The hub stores only a HASH of the registration token and clears"
          echo "     the plaintext after first read, so copying the file is the ONLY"
          echo "     way to reuse the credential — it can never be printed again."
          echo "     Delete the files on the old machine afterwards."
          echo ""
          echo "  2. ROTATE the credential — reissue it here:"
          echo "       just contribute-move {{backend}}"
          echo "     Proves identity with your GitHub token, reissues one token per"
          echo "     hub, preserves EVERY hub entry in order, and writes gh-auth.env."
          echo "     The old machine's relay stops working the moment this runs."
          echo ""
          echo "See src/docs/contributor-relay.md → 'Moving the relay to another machine'."
          exit 1
        fi
      else
        echo "ERROR: ${MSG:-No token received}"
        exit 1
      fi
    else
      # MULTI-HUB PRESERVATION (#4408). contributor.env carries positional,
      # comma-separated HIVE_HUB / HIVE_REGISTRATION_TOKEN / CONTRIBUTOR_ID
      # lists (bin/contributor-relay.js pairs them by index). This block used to
      # `cat >` a SINGLE-hub file unconditionally, so a two-hive contributor who
      # ran contribute-setup against a hive they had not registered with yet
      # silently lost the credential for the first one — a live token that the
      # hub can never reprint. Registering an ADDITIONAL hub now appends to the
      # existing lists instead, and the previous file is backed up either way.
      _PREV_HUBS=""; _PREV_TOKENS=""; _PREV_IDS=""
      if [[ -f "{{config_dir}}/contributor.env" ]]; then
        _PREV_HUBS=$(grep -m1 '^HIVE_HUB=' "{{config_dir}}/contributor.env" | cut -d= -f2- || true)
        _PREV_TOKENS=$(grep -m1 '^HIVE_REGISTRATION_TOKEN=' "{{config_dir}}/contributor.env" | cut -d= -f2- || true)
        _PREV_IDS=$(grep -m1 '^CONTRIBUTOR_ID=' "{{config_dir}}/contributor.env" | cut -d= -f2- || true)
        cp "{{config_dir}}/contributor.env" "{{config_dir}}/contributor.env.bak"
        chmod 600 "{{config_dir}}/contributor.env.bak"
      fi
      _OUT_HUBS="${_HUB}"; _OUT_TOKENS="${TOKEN}"; _OUT_IDS="${CID}"
      if [[ -n "$_PREV_HUBS" ]] && ! printf '%s' ",${_PREV_HUBS}," | grep -qF ",${_HUB},"; then
        # Only append when the three lists are already the same length; a
        # mismatched file is malformed and appending would misalign every pair.
        _N_HUBS=$(printf '%s' "$_PREV_HUBS" | tr ',' '\n' | grep -c . || true)
        _N_TOKENS=$(printf '%s' "$_PREV_TOKENS" | tr ',' '\n' | grep -c . || true)
        _N_IDS=$(printf '%s' "$_PREV_IDS" | tr ',' '\n' | grep -c . || true)
        if [[ "$_N_HUBS" == "$_N_TOKENS" && "$_N_HUBS" == "$_N_IDS" ]]; then
          _OUT_HUBS="${_PREV_HUBS},${_HUB}"
          _OUT_TOKENS="${_PREV_TOKENS},${TOKEN}"
          _OUT_IDS="${_PREV_IDS},${CID}"
          echo "Added ${_HUB} to your existing ${_N_HUBS}-hub configuration."
          echo "  (previous file kept at {{config_dir}}/contributor.env.bak)"
        else
          echo "WARNING: the positional lists in the existing contributor.env do not line up"
          echo "         (${_N_HUBS} hub(s), ${_N_TOKENS} token(s), ${_N_IDS} id(s)). Appending to a"
          echo "         malformed file would transpose every hub/token pair after the"
          echo "         mismatch, so this run writes a single-hub file instead."
          echo "         Previous file kept at {{config_dir}}/contributor.env.bak."
        fi
      fi
      cat > "{{config_dir}}/contributor.env" <<EOF
    HIVE_REGISTRATION_TOKEN=${_OUT_TOKENS}
    HIVE_HUB=${_OUT_HUBS}
    CONTRIBUTOR_ID=${_OUT_IDS}
    CONTRIBUTOR_USERNAME=${GH_USER}
    AGENT_BACKEND={{backend}}
    EOF
      # contributor.env holds HIVE_REGISTRATION_TOKEN, the sole long-lived
      # bearer credential for the contributor WebSocket. Match the 0600 perms
      # of its sibling secret files (gh-auth.env, claude-config.json) so the
      # token is not left world-readable at the default umask (0644).
      chmod 600 "{{config_dir}}/contributor.env"
    fi
    # Re-tighten on every run: existing users may already have a 0644 file
    # created before this fix. Fix it in place if present.
    chmod 600 "{{config_dir}}/contributor.env" 2>/dev/null || true
    echo "${MSG} — ${GH_USER} (${CID})"
    echo ""

    # ── {{backend}} CLI readiness was already verified in the preflight
    # above, before the credential was written and before this registration
    # ran (see #2543). Nothing left to check here — just finalize backend-
    # specific local state.
    echo "✓ {{backend}} CLI: verified during preflight."

    # Persist the LiteLLM endpoint (never the API key) for later runs
    if [[ "{{backend}}" == "litellm" && -f "{{config_dir}}/contributor.env" ]]; then
      grep -v '^HIVE_LITELLM_ENDPOINT=' "{{config_dir}}/contributor.env" > "{{config_dir}}/contributor.env.tmp" || true
      echo "HIVE_LITELLM_ENDPOINT=${HIVE_LITELLM_ENDPOINT}" >> "{{config_dir}}/contributor.env.tmp"
      mv "{{config_dir}}/contributor.env.tmp" "{{config_dir}}/contributor.env"
      # The rewrite recreates the file at the default umask (0644), dropping
      # the 0600 perms. Re-tighten so the token stays owner-only.
      chmod 600 "{{config_dir}}/contributor.env"
    fi

    # Copy CLI config for Docker container (Colima can't bind-mount files)
    if [[ "{{backend}}" == "claude" ]] && [[ -f "${HOME}/.claude.json" ]]; then
      cp "${HOME}/.claude.json" "{{config_dir}}/claude-config.json"
      chmod 600 "{{config_dir}}/claude-config.json"
      echo "Claude config staged for Docker container."
    fi

    echo ""
    echo "✓ Setup complete!"
    echo "  GitHub:  ${GH_USER}"
    echo "  CLI:     {{backend}}"
    echo "  Hub:     ${_HUB:-{{hive_hub}}}"
    echo ""
    echo "Run 'just contribute-hive' to start contributing."

# Move an ALREADY-REGISTERED contributor identity onto this machine (#4408).
# Usage: HIVE_HUB=wss://a/contribute,wss://b/contribute just contribute-move claude
#        just contribute-move claude          (re-uses the hubs already in contributor.env)
#
# WHY THIS EXISTS. contribute-setup can only bootstrap a NEW identity: the
# register endpoint is unauthenticated, so it refuses — correctly — to hand an
# existing contributor's token to whoever asks for it. On a second machine that
# left `ERROR: Already registered but no local config found.` and nothing else.
# Nothing in hive prevents running the relay from a different machine (auth is a
# plain token-hash lookup: no device binding, no IP pinning, no session
# affinity) — only the setup path was missing.
#
# WHAT IT DOES. Everything contribute-setup does — backend preflight, gh auth,
# gh-auth.env, CLI config staging — except that instead of REGISTERING it
# REISSUES, once per hub, proving identity with your GitHub token
# (POST /api/contribute/reissue-token). It then writes contributor.env with the
# positional HIVE_HUB / HIVE_REGISTRATION_TOKEN / CONTRIBUTOR_ID lists aligned
# in the SAME ORDER, which is what bin/contributor-relay.js pairs by index. A
# multi-hive contributor doing this by hand had to rotate per hub and rebuild
# those lists without transposing them; the relay refuses to start if the
# lengths disagree and misbehaves silently if the order is wrong.
#
# THIS ROTATES. Reissuing overwrites the stored hash, so the old machine's relay
# stops authenticating the moment this succeeds. That is the point — it is what
# makes the move safe to run from a machine you do not fully trust yet. If you
# want to KEEP the credential and switch back and forth, copy contributor.env
# and gh-auth.env (mode 0600) instead; the hub stores only a hash and clears the
# plaintext after first read, so a copy is the only way to reuse a token.
#
# SECURITY: this sends your GitHub token to each hub. contribute-setup
# deliberately does NOT (H7/CWE-522) because it derives the hub URL from a
# registry entry's dashboardUrl, which a poisoned registry controls. Here the
# URL comes from YOUR HIVE_HUB or YOUR existing contributor.env, and
# reissue-token authenticates by GitHub token by design — so the token has to
# go. The two guards below are what keep that honest: TLS is required for any
# non-loopback host, and every receiving host is printed and confirmed before
# anything is sent. HIVE_MOVE_ASSUME_YES=1 skips the prompt for scripted runs.
contribute-move backend="claude": check-version (contribute-check-backend backend)
    #!/usr/bin/env bash
    set -euo pipefail

    for _tool in curl jq; do
      if ! command -v "$_tool" &>/dev/null; then
        echo "ERROR: ${_tool} not found — required to talk to the hub."
        exit 1
      fi
    done

    CONF="{{config_dir}}/contributor.env"
    mkdir -p "{{config_dir}}"
    if [ -f "{{config_dir}}/profiles.yml" ] && [ "${HIVE_FORCE_MOVE:-}" != "1" ]; then
      echo "ERROR: {{config_dir}}/profiles.yml exists, so contributor.env is generated by hivectl profiles."
      echo "       'just contribute-move' rewrites contributor.env behind profiles.yml and is unsafe here."
      echo "       Use: hivectl hives reissue <name> --hub <wss://hive/contribute>"
      echo "       Or move a credential with: hivectl hives export ...; hivectl hives import ..."
      echo "       Set HIVE_FORCE_MOVE=1 only if you intentionally want the legacy contributor.env rewrite."
      exit 1
    fi
    echo "=== Move contributor identity to this machine (ClankeR) ==="
    echo "✓ Preflight passed — {{backend}} CLI is ready."
    echo ""

    # ── Which hubs ──
    # Read the existing file with grep rather than `source`: sourcing would
    # clobber the caller's HIVE_HUB (making the two sources indistinguishable)
    # and would execute whatever the file contains.
    _ENV_HUBS="${HIVE_HUB:-}"
    _FILE_HUBS=""; _FILE_USER=""
    if [[ -f "$CONF" ]]; then
      _FILE_HUBS=$(grep -m1 '^HIVE_HUB=' "$CONF" | cut -d= -f2- || true)
      _FILE_USER=$(grep -m1 '^CONTRIBUTOR_USERNAME=' "$CONF" | cut -d= -f2- || true)
    fi
    if [[ -n "$_ENV_HUBS" ]]; then
      HUBS="$_ENV_HUBS"; HUBS_FROM="HIVE_HUB"
    elif [[ -n "$_FILE_HUBS" ]]; then
      HUBS="$_FILE_HUBS"; HUBS_FROM="the existing contributor.env"
    else
      echo "ERROR: no hubs to move. Set HIVE_HUB to the hive(s) you contribute to:"
      echo "    export HIVE_HUB=wss://<hive>/contribute"
      echo "  or, for more than one, comma-separated in the order you want them:"
      echo "    export HIVE_HUB=wss://<hive-a>/contribute,wss://<hive-b>/contribute"
      echo ""
      echo "  Your hub URLs are the HIVE_HUB line of contributor.env on the old"
      echo "  machine, or the 'Connect' snippet on each hive's /contribute page."
      exit 1
    fi
    declare -a HUB_LIST=()
    while IFS= read -r _h; do
      _h="$(printf '%s' "$_h" | tr -d '[:space:]')"
      [[ -n "$_h" ]] && HUB_LIST+=("$_h")
    done < <(printf '%s\n' "$HUBS" | tr ',' '\n')
    if [[ "${#HUB_LIST[@]}" -eq 0 ]]; then
      echo "ERROR: could not parse any hub URL out of '${HUBS}' (from ${HUBS_FROM})."
      exit 1
    fi

    # ── Step 1: GitHub authentication (same as contribute-setup) ──
    echo "── Step 1/3: GitHub Authentication ──"
    if ! command -v gh &>/dev/null; then
      echo "ERROR: gh CLI not found. Install: brew install gh"
      exit 1
    fi
    if gh auth status &>/dev/null; then
      GH_USER=$(gh api user --jq '.login' 2>/dev/null || echo "")
      echo "Already authenticated as: ${GH_USER}"
      # hivecommons/hive#23930: without the workflow scope GitHub refuses to
      # push a branch, or sync a fork, that carries upstream workflow changes.
      GH_SCOPES=$(gh api -i user 2>/dev/null | tr -d '\r' | sed -n 's/^[Xx]-[Oo][Aa]uth-[Ss]copes: *//p')
      if [[ -n "$GH_SCOPES" && ",${GH_SCOPES// /}," != *",workflow,"* ]]; then
        echo "WARNING: your GitHub token has no 'workflow' scope. When upstream changes a"
        echo "         file in .github/workflows/, GitHub refuses to sync your fork or push"
        echo "         your branch, and those tasks fail. Add it with:"
        echo "           gh auth refresh -h github.com -s workflow"
      fi
    else
      echo "Logging into GitHub..."
      gh auth login --web --scopes "repo,read:org,workflow"
      GH_USER=$(gh api user --jq '.login' 2>/dev/null || echo "")
      echo "Authenticated as: ${GH_USER}"
    fi
    # hivecommons/hive#18238: the agent can read this token. A fine-grained
    # token cannot open pull requests upstream, so it is not recommended
    # (hivecommons/hive#19145).
    echo "NOTE: the agent you run for the hive can read this GitHub token. A classic"
    echo "      token with the 'repo' scope can push to EVERY repository you can write to."
    echo "      Do not swap it for a fine-grained token: one cannot open pull requests on"
    echo "      the upstream repositories, so every task would fail. Narrowing this token"
    echo "      is tracked in hivecommons/hive#19145."
    GH_TOKEN=$(gh auth token 2>/dev/null || echo "")
    if [[ -z "$GH_USER" || -z "$GH_TOKEN" ]]; then
      echo "ERROR: could not read your GitHub identity or token from gh."
      echo "  Try: gh auth login --web --scopes 'repo,read:org,workflow'"
      exit 1
    fi
    # gh-auth.env is the second file contribute-hive hard-requires, and nothing
    # used to say so — it exits with the same "Not set up yet. Run: just
    # contribute-setup <cli>" when it is missing, pointing at the command that
    # cannot run on this machine. Written here so the move produces a machine
    # that can actually start the relay.
    echo "GH_TOKEN=${GH_TOKEN}" > "{{config_dir}}/gh-auth.env"
    chmod 600 "{{config_dir}}/gh-auth.env"
    if [[ -n "$_FILE_USER" && "$_FILE_USER" != "$GH_USER" ]]; then
      echo ""
      echo "WARNING: the contributor.env already here belongs to ${_FILE_USER},"
      echo "         but gh is authenticated as ${GH_USER}. Continuing would"
      echo "         replace it with ${GH_USER}'s identity."
    fi
    echo ""

    # ── Step 2: confirm, then reissue per hub ──
    echo "── Step 2/3: Reissue (${#HUB_LIST[@]} hub(s), from ${HUBS_FROM}) ──"
    declare -a HTTP_LIST=()
    for _hub in "${HUB_LIST[@]}"; do
      _http=$(printf '%s' "$_hub" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
      case "$_http" in
        https://*) : ;;
        http://127.0.0.1*|http://localhost*|http://[::1]*|http://0.0.0.0*)
          # Loopback only: a plaintext hop that never leaves the machine. Any
          # other http:// host would put the GitHub token on the wire in clear.
          : ;;
        http://*)
          echo "ERROR: ${_hub} is not TLS-protected."
          echo "       Reissuing sends your GitHub token to that host, so this"
          echo "       refuses anything but wss:// (or loopback for local testing)."
          exit 1 ;;
        *)
          echo "ERROR: could not derive an HTTP base from '${_hub}'."
          echo "       Expected wss://<host>/contribute."
          exit 1 ;;
      esac
      HTTP_LIST+=("$_http")
    done
    echo "Your GitHub token will be sent to, and a NEW registration token issued by:"
    for _http in "${HTTP_LIST[@]}"; do echo "  - ${_http}"; done
    echo ""
    echo "This ROTATES the credential. Any relay still running elsewhere with the"
    echo "old token stops authenticating as soon as this completes."
    if [[ "${HIVE_MOVE_ASSUME_YES:-}" != "1" ]]; then
      # `|| _ANS=""` matters: read returns non-zero at EOF (a piped or
      # </dev/null stdin), and under `set -e` that would kill the recipe before
      # it could say why it stopped.
      read -r -p "Continue? [y/N] " _ANS || _ANS=""
      if [[ ! "${_ANS:-}" =~ ^[Yy]$ ]]; then
        echo "Aborted — nothing was sent and nothing was changed."
        exit 1
      fi
    fi
    echo ""

    # Rotations take effect on the hub as they happen, so a later failure must
    # NOT discard the tokens already issued — that would lock the contributor
    # out of the hubs that succeeded, with no way to reprint those tokens. Every
    # success is written; the failures are named and the exit status is red.
    NEW_TOKENS=""; NEW_IDS=""; OK_HUBS=""; FAILED=""
    for _i in "${!HUB_LIST[@]}"; do
      _hub="${HUB_LIST[$_i]}"; _http="${HTTP_LIST[$_i]}"
      printf '  %s ... ' "$_http"
      # Deliberately NOT `curl -f`: -f discards the response body on an HTTP
      # error, and the body is where the hub says WHY — "Not registered as a
      # contributor", "Account revoked", "Invalid or missing GitHub token".
      # Those three need three different actions, and collapsing them into one
      # "request failed" is what sends people to read the Go source.
      _BODY=$(mktemp)
      _CODE=$(curl -s --max-time 20 -o "$_BODY" -w '%{http_code}' \
        -X POST "${_http}/api/contribute/reissue-token" \
        -H "Authorization: Bearer ${GH_TOKEN}" 2>/dev/null) || _CODE="000"
      _RESP=$(cat "$_BODY"); rm -f "$_BODY"
      if [[ "$_CODE" == "000" ]]; then
        echo "FAILED (unreachable)"
        FAILED="${FAILED}\n    ${_hub} — could not connect"
        continue
      fi
      _T=""; _C=""; _E=""
      if printf '%s' "$_RESP" | jq empty 2>/dev/null; then
        _T=$(printf '%s' "$_RESP" | jq -r '.registration_token // empty')
        _C=$(printf '%s' "$_RESP" | jq -r '.contributor_id // empty')
        _E=$(printf '%s' "$_RESP" | jq -r '.error // .message // empty')
      else
        _E="non-JSON response: ${_RESP:0:120}"
      fi
      if [[ "$_CODE" != "200" || -z "$_T" || -z "$_C" ]]; then
        echo "FAILED (HTTP ${_CODE})"
        FAILED="${FAILED}\n    ${_hub} — HTTP ${_CODE}: ${_E:-no token in response}"
        continue
      fi
      echo "reissued (${_C})"
      OK_HUBS="${OK_HUBS:+${OK_HUBS},}${_hub}"
      NEW_TOKENS="${NEW_TOKENS:+${NEW_TOKENS},}${_T}"
      NEW_IDS="${NEW_IDS:+${NEW_IDS},}${_C}"
    done
    echo ""

    if [[ -z "$OK_HUBS" ]]; then
      echo "ERROR: no hub reissued a token — contributor.env was NOT written."
      printf 'Failures:%b\n' "$FAILED"
      echo ""
      echo "  * 'Not registered as a contributor' means this identity has no profile"
      echo "    on that hive yet — that is a first-time setup: just contribute-setup {{backend}}"
      echo "  * A 401 means gh is authenticated as someone else, or the token lacks"
      echo "    the read:org scope."
      exit 1
    fi

    # ── Step 3: write contributor.env, preserving hub ORDER and extra keys ──
    echo "── Step 3/3: Writing ${CONF} ──"
    if [[ -f "$CONF" ]]; then
      cp "$CONF" "${CONF}.bak"
      chmod 600 "${CONF}.bak"
      echo "  previous file kept at ${CONF}.bak"
    fi
    # Keys this recipe owns are rewritten; anything else an operator or an
    # earlier setup put in the file (HIVE_LITELLM_ENDPOINT, for one) is carried
    # across verbatim rather than silently dropped.
    EXTRA=""
    if [[ -f "${CONF}.bak" ]]; then
      EXTRA=$(grep -vE '^(HIVE_REGISTRATION_TOKEN|HIVE_HUB|CONTRIBUTOR_ID|CONTRIBUTOR_USERNAME|AGENT_BACKEND)=' "${CONF}.bak" || true)
    fi
    {
      printf 'HIVE_REGISTRATION_TOKEN=%s\n' "$NEW_TOKENS"
      printf 'HIVE_HUB=%s\n' "$OK_HUBS"
      printf 'CONTRIBUTOR_ID=%s\n' "$NEW_IDS"
      printf 'CONTRIBUTOR_USERNAME=%s\n' "$GH_USER"
      printf 'AGENT_BACKEND=%s\n' "{{backend}}"
      [[ -n "$EXTRA" ]] && printf '%s\n' "$EXTRA"
    } > "$CONF"
    chmod 600 "$CONF"

    # Same CLI config staging contribute-setup does (Colima cannot bind-mount files).
    if [[ "{{backend}}" == "claude" ]] && [[ -f "${HOME}/.claude.json" ]]; then
      cp "${HOME}/.claude.json" "{{config_dir}}/claude-config.json"
      chmod 600 "{{config_dir}}/claude-config.json"
      echo "  Claude config staged for the container."
    fi

    echo ""
    if [[ -n "$FAILED" ]]; then
      echo "⚠ Moved with errors."
      printf '  These hubs did NOT rotate and are not in contributor.env:%b\n' "$FAILED"
      echo "  The ones that did are written and usable. Re-run to retry the rest."
    else
      echo "✓ Move complete!"
    fi
    echo "  GitHub:  ${GH_USER}"
    echo "  CLI:     {{backend}}"
    echo "  Hubs:    ${OK_HUBS}"
    echo ""
    echo "The old machine's relay no longer authenticates. Stop it and delete"
    echo "${CONF} and {{config_dir}}/gh-auth.env there."
    echo ""
    echo "Run 'just contribute-hive' to start contributing from here."
    if [[ -n "$FAILED" ]]; then exit 1; fi

# Start contributing — containerized (default; docker or podman) or local mode
# Usage: just contribute-hive              (container, default CLI from setup)
#        just contribute-hive copilot      (container, copilot backend)
#        just contribute-hive claude local  (UNCONFINED, on your host — see #4918)
#        just contribute-hive omp krun     (container in a krun microVM — #12199)
#        just contribute-hive-instance acme (isolated relay for profile acme)
#
# Accepted modes: docker (the default container mode), local, krun. `krun` is
# the same as HIVE_CONTAINER_OCI_RUNTIME=krun and goes through the same
# preflight. An unknown backend or mode is refused before anything is pulled
# or started (#13249).
#
# Container mode is the default and is the confined one. Local mode runs the
# backend CLI as your own user on your own machine with permission gating
# bypassed and no workspace confinement; the recipe warns about that at launch.
# Runtime: auto-detects docker then podman (discovery order, not posture —
# see src/docs/podman-rootless-ci.md); force with HIVE_CONTAINER_RUNTIME=podman
# Hardened mode (opt-in): HIVE_CONTAINER_OCI_RUNTIME=krun runs the container in a
# krun microVM under rootless podman, failing closed (#12199); interactive
# sessions are reached through the VM console with podman attach (#12202).
contribute-hive backend="" mode="docker": check-version
    #!/usr/bin/env bash
    set -euo pipefail
    # #28226: an auto-update restart asks for this script, not for a launch
    # (see "Auto-update restart" below).
    if [[ -n "${HIVE_LAUNCHER_RENDER:-}" ]]; then
      cp -- "$0" "${HIVE_LAUNCHER_RENDER}"
      exit 0
    fi
    if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" ]]; then
      export HIVE_CONTRIBUTOR_CONFIG_DIR="{{config_dir}}"
      export HIVE_CONTRIBUTOR_ENV="{{config_dir}}/contributor.env"
      # The pid record is per INSTANCE (contributor-relay.<instance>.pid),
      # resolved by bin/contributor-local-relay.sh in the local branch and by
      # the relay itself; pinning one filename here would make every instance
      # share (and overwrite) one record.
      export HIVE_HUBS_SEEN_FILE="{{config_dir}}/hubs-seen.json"
      export HIVE_RELAY_STATUS_FILE="{{config_dir}}/relay-status.json"
      export HIVE_RELAY_ACTIVITY_FILE="{{config_dir}}/relay-activity.jsonl"
      export HIVE_RELAY_AUDIT_DIR="{{config_dir}}/relay-audit"
      export HIVE_MCP_CONFIG_FILE="{{config_dir}}/mcp.json"
      export HIVE_TASK_FILE="{{config_dir}}/contributor-task.json"
      export HIVE_GH_TOKEN_CACHE="{{config_dir}}/contributor-gh-token.cache"
    fi
    if [[ ! -f "{{config_dir}}/contributor.env" ]]; then
      echo "Not set up yet. Run: just contribute-setup <cli>"
      exit 1
    fi

    if [[ ! -f "{{config_dir}}/gh-auth.env" ]]; then
      echo "Not set up yet. Run: just contribute-setup <cli>"
      exit 1
    fi
    _MLX_LAUNCH_MODEL="${HIVE_MLX_LAUNCH_MODEL:-}"
    _REQUESTED_MODEL="${AGENT_MODEL:-}"
    _REQUESTED_EFFORT="${AGENT_REASONING_EFFORT:-}"
    set -a
    source "{{config_dir}}/gh-auth.env"
    source "{{config_dir}}/contributor.env"
    set +a
    export AGENT_MODEL="${_REQUESTED_MODEL:-${AGENT_MODEL:-}}"
    export AGENT_REASONING_EFFORT="${_REQUESTED_EFFORT:-${AGENT_REASONING_EFFORT:-}}"
    unset _REQUESTED_MODEL _REQUESTED_EFFORT
    # Launcher diagnostics (#22606): with HIVE_CONSOLE_DIAGNOSTICS opting a hive
    # in, the launch summary also goes, sanitized, to a contributor-private
    # spool. The terminal text is unchanged; without the opt-in (or without
    # node on the host) this is a plain pass-through.
    _console_launcher() {
      if [[ -n "${HIVE_CONSOLE_DIAGNOSTICS:-}" ]] && command -v node >/dev/null 2>&1; then
        node "{{justfile_directory()}}/bin/lib/contributor-console.js" launcher "{{config_dir}}/contributor-console-launcher.jsonl" || true
      else
        cat
      fi
    }
    # Retired hosted-hive apex: a contributor.env written before the
    # *.hive.kubestellar.io -> *.hive.hivecommons.dev move names a host the
    # certificate no longer covers. Relocate in-memory (label intact) so the
    # Hub: line below and a local-mode relay name the live host; the container
    # path does the same inside bin/contributor-agent.sh.
    _RETIRED_HUB_HOST="{{legacy_hive_hub}}"; _RETIRED_HUB_HOST="${_RETIRED_HUB_HOST#wss://}"; _RETIRED_HUB_HOST="${_RETIRED_HUB_HOST%%/*}"
    if [[ "${HIVE_HUB:-}" == *"${_RETIRED_HUB_HOST}"* ]]; then
      _MOVED_HUB="${HIVE_HUB//.${_RETIRED_HUB_HOST}/.hive.hivecommons.dev}"
      _MOVED_HUB="${_MOVED_HUB//\/\/${_RETIRED_HUB_HOST}\//\/\/hive.hivecommons.dev\/}"
      echo "WARNING: HIVE_HUB=${HIVE_HUB} uses the retired ${_RETIRED_HUB_HOST} domain; using ${_MOVED_HUB} instead."
      echo "         Update the HIVE_HUB line in {{config_dir}}/contributor.env (or re-run 'just contribute-setup') to silence this."
      export HIVE_HUB="$_MOVED_HUB"
      unset _MOVED_HUB
    fi
    unset _RETIRED_HUB_HOST
    # Handle "just contribute-hive local" (backward compat)
    _BACKEND="{{backend}}"
    _MODE="{{mode}}"
    if [[ "$_BACKEND" == "local" || "$_BACKEND" == "docker" || "$_BACKEND" == "krun" ]]; then
      # The shortcut only stands in for an omitted backend; a second word is
      # then a second mode (`krun local`, #13249), not something to discard.
      if [[ "$_MODE" != "docker" ]]; then
        echo "ERROR: '${_BACKEND}' and '${_MODE}' are both modes; give at most one."
        echo "  Usage: just contribute-hive [backend] [docker|local|krun]"
        exit 1
      fi
      _MODE="$_BACKEND"
      _BACKEND=""
    fi
    if [[ -n "$_BACKEND" ]]; then
      BACKEND="$_BACKEND"
    else
      BACKEND="${AGENT_BACKEND:-claude}"
    fi
    # qwen and crush are host-installed headless-only backends: the
    # contributor image does not install them, so a container launch would
    # only fail later with "CLI not found". Say so now.
    if [[ "$BACKEND" == "qwen" || "$BACKEND" == "crush" || "$BACKEND" == "droid" || "$BACKEND" == "codewhale" || "$BACKEND" == "kiro" || "$BACKEND" == "grok" || "$BACKEND" == "hermes" || "$BACKEND" == "openclaw" ]]; then
      if [[ "$_MODE" != "local" ]]; then
        echo "ERROR: ${BACKEND} runs only in local mode (it is not in the contributor image)."
        echo "  just contribute-hive ${BACKEND} local"
        exit 1
      fi
    fi
    # Refuse an unknown backend before the image pull (#13249): the container
    # would otherwise start and only then report "<backend> CLI not found".
    # Same list contribute-check-backend accepts.
    case "$BACKEND" in
      claude|copilot|gemini|bob|goose|codex|pi|litellm|agy|opencode|kilo|openhands|muse|omp|qwen|crush|droid|codewhale|kiro|grok|hermes|openclaw) ;;
      *)
        echo "ERROR: Unknown backend '${BACKEND}'. Supported: claude, copilot, goose, codex, pi, bob, agy, litellm, opencode, kilo, muse, omp, openhands, qwen, crush, droid, codewhale, kiro, grok, hermes, openclaw"
        echo "  Usage: just contribute-hive [backend] [docker|local|krun]"
        exit 1
        ;;
    esac
    # Refuse an unknown mode too (#13249): anything but `local` used to fall
    # through to a plain container, so `claude krun` silently ran without krun.
    # `krun` as a mode is HIVE_CONTAINER_OCI_RUNTIME=krun (container mode in a
    # microVM) and goes through the krun preflight below.
    case "$_MODE" in
      docker|local) ;;
      krun)
        if [[ -n "${HIVE_CONTAINER_OCI_RUNTIME:-}" && "${HIVE_CONTAINER_OCI_RUNTIME}" != "krun" ]]; then
          echo "ERROR: mode 'krun' conflicts with HIVE_CONTAINER_OCI_RUNTIME=${HIVE_CONTAINER_OCI_RUNTIME}."
          echo "  Unset HIVE_CONTAINER_OCI_RUNTIME (environment and contributor.env), or drop 'krun'."
          exit 1
        fi
        HIVE_CONTAINER_OCI_RUNTIME=krun
        _MODE=docker
        ;;
      *)
        echo "ERROR: Unknown mode '${_MODE}'. Accepted: docker (default), local, krun"
        echo "  Usage: just contribute-hive [backend] [docker|local|krun]"
        exit 1
        ;;
    esac
    export AGENT_BACKEND="$BACKEND"
    # krun mode (#12199): HIVE_CONTAINER_OCI_RUNTIME=krun runs the contributor
    # container inside a libkrun microVM. Opt-in only; unset or empty leaves
    # this launch exactly as it was. Read as a shell variable (not a just
    # env() call) so a value set only in contributor.env, sourced above,
    # counts too. Once asked for, krun is never silently dropped: every
    # unsupported combination is refused here, before anything starts.
    KRUN_MODE=false
    if [[ -n "${HIVE_CONTAINER_OCI_RUNTIME:-}" ]]; then
      if [[ "${HIVE_CONTAINER_OCI_RUNTIME}" != "krun" ]]; then
        echo "ERROR: HIVE_CONTAINER_OCI_RUNTIME=${HIVE_CONTAINER_OCI_RUNTIME} is not supported."
        echo "  The only accepted value is 'krun' (a libkrun microVM under rootless podman)."
        echo "  Kata Containers is not supported here: it does not run under podman."
        echo "  Unset HIVE_CONTAINER_OCI_RUNTIME (environment and contributor.env) for a plain container."
        exit 1
      fi
      KRUN_MODE=true
      if [[ "$(uname -s)" == "Darwin" ]]; then
        echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) is not supported on macOS."
        echo "  On macOS, podman's containers already run inside a Linux VM (podman machine);"
        echo "  krun mode needs a Linux host with /dev/kvm."
        exit 1
      fi
      if [[ "$_MODE" == "local" ]]; then
        echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) cannot be combined with local mode."
        echo "  Local mode runs the backend on this host; krun mode is container mode in a microVM."
        echo "  Drop 'local', or unset HIVE_CONTAINER_OCI_RUNTIME to run on the host."
        exit 1
      fi
      if [[ "$BACKEND" == "pi" ]]; then
        echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) does not support backend 'pi'."
        echo "  pi needs host networking to find a local model server, which a microVM cannot share."
        exit 1
      fi
      # omp gets pi's host-networking exception only when the operator opted
      # in (HIVE_OMP_HOST_NETWORK=1) AND a model that does its work (the
      # primary, with prewalk on the prewalk target, or a model named in
      # task.agentModelOverrides) is served on this
      # host (see the omp case of the CLI staging below), so only that omp is
      # refused here. Without the opt-in, or on hosted models, omp runs in
      # krun on its own network as every other backend does.
      if [[ "$BACKEND" == "omp" && "${HIVE_OMP_HOST_NETWORK:-}" == "1" ]] \
        && KRUN_OMP_LOCAL="$(node bin/omp-backend.js --needs-host-network "${HOME}/.omp" "${AGENT_MODEL:-}" 2>/dev/null)"; then
        echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) does not support backend 'omp' with HIVE_OMP_HOST_NETWORK=1 and a model served on this host."
        echo "  ${KRUN_OMP_LOCAL}; omp needs host networking to reach it, which a microVM cannot share."
        echo "  Pick hosted models (AGENT_MODEL=provider/model, or modelRoles.default in ~/.omp/agent/config.yml, a hosted prewalk.into or prewalk off, and no local task.agentModelOverrides), unset HIVE_OMP_HOST_NETWORK, or drop krun mode."
        exit 1
      fi
      # Interactive krun mode (#12202) needs no headless entry: the session
      # is reached through the VM console (podman attach), never exec.
      if [[ "${CONTRIBUTOR_MODE:-}" == "headless" ]]; then
        # The relay's own HEADLESS_BACKENDS table is the source of truth (same
        # extraction bin/test_backend_smoke.sh uses). Empty means the table could
        # not be read, which refuses rather than guesses.
        KRUN_HEADLESS_BACKENDS="$(sed -n '/^const HEADLESS_BACKENDS = {$/,/^};$/p' bin/contributor-relay.js 2>/dev/null \
          | grep -E '^  [a-z]+: \{' | sed -E 's/^  ([a-z]+):.*/\1/' | tr '\n' ' ' || true)"
        if [[ " ${KRUN_HEADLESS_BACKENDS} " != *" ${BACKEND} "* ]]; then
          echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) does not support backend '${BACKEND}' headless."
          echo "  CONTRIBUTOR_MODE=headless and the relay has no headless entry for '${BACKEND}'."
          echo "  Headless backends: ${KRUN_HEADLESS_BACKENDS:-(could not read bin/contributor-relay.js)}"
          echo "  Unset CONTRIBUTOR_MODE to run '${BACKEND}' interactively through the VM console."
          exit 1
        fi
      fi
    fi
    # opencode and openhands run headless only: opencode is in
    # HEADLESS_ONLY_BACKENDS in bin/contributor-relay.js, and the container
    # entrypoint forces both. The host side must agree, in container mode too,
    # or it offers a `tmux attach` to a container with no session and takes
    # the interactive krun branch.
    if [[ "$BACKEND" == "opencode" || "$BACKEND" == "openhands" ]]; then
      export CONTRIBUTOR_MODE=headless
    fi
    # MLX-only launch override: preserve an explicit selection over saved profiles.
    if [[ -n "${_MLX_LAUNCH_MODEL:-}" ]]; then
      if [[ "$BACKEND" != "pi" || "$_MLX_LAUNCH_MODEL" != mlx/* ]]; then
        echo "ERROR: MLX launcher requires the Pi backend and an mlx/<model> selection."
        exit 1
      fi
      export AGENT_MODEL="$_MLX_LAUNCH_MODEL"
    fi
    unset HIVE_MLX_LAUNCH_MODEL _MLX_LAUNCH_MODEL
    # End MLX-only launch override.
    # Gate every launch path here, including the krun smoke container below.
    if command -v node >/dev/null 2>&1; then
      HIVE_HUB="${HIVE_HUB:-{{hive_hub}}}" \
        node "{{justfile_directory()}}/bin/contributor-relay.js" --check-admission
    elif [[ "$_MODE" == "local" ]]; then
      echo "ERROR: Node.js is required for the local contributor relay. Install Node.js or use container mode." >&2
      exit 1
    else
      echo "NOTE: Node.js is not installed; hive admission will be checked inside the contributor container." >&2
    fi
    if [[ "$BACKEND" == "cline" ]]; then
      export CONTRIBUTOR_MODE=headless
      if ! command -v "${HIVE_CLINE_RUNNER:-crux}" >/dev/null 2>&1; then
        echo "ERROR: Cline requires a current crux (or HIVE_CLINE_RUNNER=hive) with cline-turn support."
        exit 1
      fi
      "${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --check
    fi
    # Bob has no headless credential other than its API key — without it the
    # agent would launch and sit at Bob's key prompt forever. Fail fast.
    if [[ "$BACKEND" == "bob" && -z "${BOB_API_KEY:-}" && -z "${BOBSHELL_API_KEY:-}" ]]; then
      echo "ERROR: BOB_API_KEY (or legacy BOBSHELL_API_KEY) not set — Bob cannot authenticate."
      echo "  export BOB_API_KEY=your-bob-api-key"
      echo "  then re-run: just contribute-hive bob"
      exit 1
    fi
    if [[ "$BACKEND" == "pi" ]]; then
      if ! PI_READINESS=$(node bin/pi-backend.js "${AGENT_MODEL:-}" 2>&1); then
        echo "ERROR: ${PI_READINESS}"
        echo "  export AGENT_MODEL=provider/model"
        exit 1
      fi
      echo "HIVE_BACKEND_READINESS=${PI_READINESS}"
      if [[ "${AGENT_MODEL}" == mlx/* ]]; then
        node bin/mlx-backend.js check "${AGENT_MODEL}"
      fi
      # This recipe runs in its own shell, so narrowing the environment does not
      # alter the contributor's login shell. It does ensure both local relay/CLI
      # launches and the container path can see only the selected provider's
      # official credential variables.
      while IFS= read -r name; do
        if [[ -n "$name" ]]; then unset "$name"; fi
      done < <(node bin/pi-backend.js --unselected-env-names "${AGENT_MODEL}")
    fi
    echo "=== Hive Contributor Agent (ClankeR) ==="
    echo "Backend:  ${BACKEND}"
    # The SOURCED value, not {{hive_hub}}. `hive_hub := env("HIVE_HUB", …)` is
    # resolved by just at PARSE time, from the environment just itself was
    # started with — but HIVE_HUB arrives only when this recipe sources
    # contributor.env above. Interpolating {{hive_hub}} here therefore printed
    # the built-in default on every machine whose hub comes from the config
    # file, i.e. every hosted spoke, while the relay connected somewhere else
    # entirely. Same shape as the ${_HUB:-{{hive_hub}}} fallback contribute-setup
    # already uses.
    echo "Hub:      ${HIVE_HUB:-{{hive_hub}}}"
    echo "GitHub:   $(gh api user --jq '.login' 2>/dev/null || echo 'authenticated')"
    echo ""

    if [[ "$_MODE" == "local" ]]; then
      # ── Local mode: tmux session + relay (same as container, but on host) ──
      #
      # One local relay per INSTANCE RECORD (#14833, concurrent isolated
      # relays #24315): the default instance owns contributor-relay.pid and a
      # named instance (HIVE_CONTRIBUTOR_INSTANCE, as the named-instance
      # recipes set) owns contributor-relay.<instance>.pid, which is the only
      # evidence that relay exists. Distinct instances run side by side; two
      # processes that would share one record are refused here (and again
      # atomically by the relay itself), so the second can never overwrite the
      # only record of the first.
      source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
      if ! hive_refuse_if_local_relay_running; then
        exit 1
      fi
      # Hand the relay the exact record this guard just checked, so both halves
      # agree on the path even if the key derivation ever changes.
      export HIVE_RELAY_PID_FILE="$(hive_relay_pid_file)"

      # SAY WHAT THIS MODE COSTS (#4918). The backend CLI runs as THIS user on
      # THIS machine. Claude-family agents now get Claude Code's native OS
      # sandbox on this path, and Codex keeps its workspace-write sandbox.
      # Backends without a sandbox (and either backend's explicit dangerous
      # bypass) remain unconfined. Container mode — the DEFAULT, which is why
      # the recipe's `mode` parameter defaults to "docker" — remains the
      # backend-independent boundary.
      #
      # An operator picking `local` was previously told nothing about that
      # difference: the recipe's own usage line described it only as "native
      # mode". #4918 is what the silence cost. An agent doing entirely correct
      # work on an assigned third-party repo ran that repo's own test suite; a
      # latent defect in two of its tests let a hook escape its stubs and call
      # `rpm-ostree kargs --append-if-missing=...` against the operator's REAL
      # deployment, raising three polkit dialogs on their desktop. Nothing was
      # written, and the only reason is that the process happened to lack
      # privilege. No compromise was involved.
      #
      # The message names what IS still constrained, deliberately, so it reads
      # as a boundary statement rather than an alarm. The agent_sandbox Podman
      # path is hub-side only; it does not exist on this contributor path.
      _local_truthy() {
        case "${1:-}" in 1|true|TRUE|yes|YES|on|ON) return 0 ;; *) return 1 ;; esac
      }
      # Three postures, not two — an operator reading this banner needs to
      # know which one they're actually getting:
      #   sandboxed   — an OS-enforced filesystem boundary (claude/litellm's
      #                 native sandbox, codex/copilot's own sandbox modes)
      #   denylisted  — a command-name floor with NO filesystem boundary
      #                 (opencode's permission.bash denials); real, but not a
      #                 sandbox, and saying "confined" here would be exactly
      #                 the overclaim #4918 is about
      #   unconfined  — nothing at all unless the operator opted in
      _LOCAL_POSTURE="unconfined"
      case "$BACKEND" in
        claude|litellm)
          if ! _local_truthy "${HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX:-}"; then
            _LOCAL_POSTURE="sandboxed"
          fi
          ;;
        codex)
          if ! _local_truthy "${HIVE_CODEX_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX:-}"; then
            _LOCAL_POSTURE="sandboxed"
          fi
          ;;
        copilot)
          if ! _local_truthy "${HIVE_COPILOT_DANGEROUSLY_BYPASS_SANDBOX:-}" \
              && copilot --help 2>&1 | grep -qe '--sandbox'; then
            _LOCAL_POSTURE="sandboxed"
          fi
          ;;
        opencode)
          if ! _local_truthy "${HIVE_OPENCODE_DANGEROUSLY_ALLOW_HOST_STATE:-}" \
              && command -v jq >/dev/null 2>&1; then
            _LOCAL_POSTURE="denylisted"
          fi
          ;;
        bob)
          if ! _local_truthy "${HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE:-}"; then
            _LOCAL_POSTURE="denylisted"
          fi
          ;;
      esac
      case "$_LOCAL_POSTURE" in
        sandboxed)
          echo "🔒 LOCAL MODE — workspace write confinement is enabled for ${BACKEND}."
          echo ""
          echo "    The CLI still runs as $(id -un) on this machine, but commands and"
          echo "    file edits may write only under the agent state directory and"
          echo "    ${HIVE_WORKSPACE_DIR:-$HOME/workspace}."
          if [[ "$BACKEND" == "claude" || "$BACKEND" == "litellm" ]]; then
            echo "    Claude's native sandbox is mandatory: startup fails rather than"
            echo "    falling back unconfined when its OS sandbox is unavailable."
          elif [[ "$BACKEND" == "copilot" ]]; then
            echo "    Copilot's own --sandbox flag (OS-enforced: Seatbelt on macOS,"
            echo "    bubblewrap on Linux) provides the boundary."
          fi
          echo ""
          echo "    Container mode remains the stronger backend-independent boundary:"
          echo "      just contribute-hive ${BACKEND}"
          echo ""
          ;;
        denylisted)
          echo "🟡 LOCAL MODE — ${BACKEND} is NOT filesystem-confined, but named"
          echo "    host-state commands are denied."
          echo ""
          if [[ "$BACKEND" == "bob" ]]; then
            echo "    Bob has no OS sandbox and no filesystem write-allowlist. The same"
            echo "    command family the claude deny-list covers (sudo, pkexec, ...) is"
            echo "    denied via a Bob approval setting plus a PreToolUse hook, but this is"
            echo "    a command-name floor, not a boundary, and it has NOT been verified"
            echo "    against a live Bob yet (see src/docs/bob-guard-validation.md)."
            echo "    Anything not on that list is unconstrained."
          else
            echo "    opencode has no OS sandbox and no filesystem write-allowlist. The"
            echo "    same command family the claude deny-list covers (sudo, pkexec,"
            echo "    rpm-ostree, bootc, ...) is denied via opencode's own permission"
            echo "    config, but this is a command-name floor, not a boundary: anything"
            echo "    not on that list, and anything reached another way, is unconstrained."
          fi
          echo ""
          echo "    Container mode remains the stronger backend-independent boundary:"
          echo "      just contribute-hive ${BACKEND}"
          echo ""
          ;;
        *)
          echo "⚠️  LOCAL MODE — the agent is NOT confined to a workspace."
          echo ""
          echo "    The backend CLI runs as $(id -un) on this machine, with permission"
          echo "    prompts bypassed. It can read and write anything your user can,"
          echo "    including files outside ${HIVE_WORKSPACE_DIR:-$HOME/workspace}."
          echo "    Assigned repos are third-party code and their test suites run for real."
          echo ""
          if [[ "$BACKEND" == "claude" || "$BACKEND" == "litellm" || "$BACKEND" == "codex" || "$BACKEND" == "copilot" ]]; then
            echo "    Still constrained: supported host-state commands are denied, and no"
            echo "    agent receives a GitHub token or pushes directly."
            echo "    NOT constrained: everything else your user can reach."
          else
            echo "    ${BACKEND} has no sandbox, filesystem allowlist, or command deny-list"
            echo "    hive can wire on this path — nothing stands between the agent and"
            echo "    anything your user can reach. No agent receives a GitHub token or"
            echo "    pushes directly, but that is the only guardrail left."
          fi
          echo ""
          echo "    For a confined agent, drop 'local' and use container mode:"
          echo "      just contribute-hive ${BACKEND}"
          echo ""
          ;;
      esac
      if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" ]]; then
        TMUX_SESSION="$(hive_instance_tmux_session "$HIVE_CONTRIBUTOR_INSTANCE")"
      else
        TMUX_SESSION="hive-${BACKEND}-$(head -c 2 /dev/urandom | od -An -tx1 | tr -d ' ')"
      fi
      SCRIPT_DIR="$(pwd)/bin"
      RELAY="${SCRIPT_DIR}/contributor-relay.js"

      if [[ ! -f "$RELAY" ]]; then
        echo "ERROR: Run from the hive repo root (need bin/contributor-relay.js)"
        exit 1
      fi
      source "${SCRIPT_DIR}/lib/contributor-agent-env.sh"

      # Install the doctor filing helper for native relays before launching the
      # agent so both interactive and headless agents inherit its PATH.
      if ! command -v hive-doctor-file >/dev/null 2>&1; then
        DOCTOR_BIN_DIR="${XDG_CACHE_HOME:-${HOME}/.cache}/hive/bin"
        if command -v go >/dev/null 2>&1 && mkdir -p "$DOCTOR_BIN_DIR" && \
            (cd "$(dirname "$SCRIPT_DIR")/src" && go build -o "$DOCTOR_BIN_DIR/hive-doctor-file" ./cmd/hive-doctor-file); then
          export PATH="$DOCTOR_BIN_DIR:$PATH"
        elif [[ -x "$DOCTOR_BIN_DIR/hive-doctor-file" ]]; then
          export PATH="$DOCTOR_BIN_DIR:$PATH"
        else
          echo "NOTE: hive-doctor-file is unavailable; doctor reports must stay in run output. Install it with Go or use the contributor image." >&2
        fi
      fi

      # The hub's assignment prompt tells the agent to clone into
      # "$HIVE_WORKSPACE_DIR/<owner>/<repo>" (buildTaskPrompt in
      # src/pkg/dashboard/contribute_ws.go). Only the CONTAINER entrypoint
      # (bin/contributor-agent.sh, via Dockerfile.contributor) ever gave that
      # variable a value, and local mode does not run that script — so on this
      # path it was unset and the prompt expanded to "/<owner>/<repo>", an
      # unwritable path at filesystem root.
      #
      # What each agent did with that was its own improvisation. Observed live:
      # agy silently worked in $PWD instead — which in local mode IS the hive
      # checkout the relay was launched from, so a task branch-switched the
      # relay's own source tree and left a nested clone inside it.
      #
      # agy is local-only (its Google OAuth flow cannot authenticate in a
      # container, see contribute-k8s below), so every agy contributor is
      # forced onto the one path that lacked this default.
      #
      # Same default and mkdir as the container entrypoint, so both paths agree.
      export HIVE_WORKSPACE_DIR="${HIVE_WORKSPACE_DIR:-${HOME}/workspace}"
      mkdir -p "$HIVE_WORKSPACE_DIR"
      echo "Workspace: ${HIVE_WORKSPACE_DIR}"

      # Start ollama silently if needed for goose
      if [[ "$BACKEND" == "goose" && "${GOOSE_PROVIDER:-}" == "ollama" ]]; then
        if ! curl -sf http://localhost:11434/api/tags > /dev/null 2>&1; then
          echo "Starting ollama (silent)..."
          OLLAMA_FLASH_ATTENTION=1 nohup ollama serve > /dev/null 2>&1 &
          disown
          sleep 2
        fi
        if ! curl -sf http://localhost:11434/api/tags > /dev/null 2>&1; then
          echo "WARNING: ollama failed to start. Install: https://ollama.com/download"
        fi
      fi

      # Ensure ws module is available
      if ! node -e "require('ws')" 2>/dev/null; then
        echo "Installing ws module..."
        npm install ws 2>/dev/null || { echo "ERROR: npm install ws failed"; exit 1; }
      fi

      # Get CLI binary and permission flags from backends.conf
      #
      # HIVE_AGENT_CWD is exported BEFORE the permission flags are resolved:
      # claude_family_local_perm_flag_shell grants it as a writable root
      # (#6082), so it must exist in the environment when that function runs.
      # The directory's rationale is with the cd below, where it is used.
      export HIVE_AGENT_CWD="${XDG_STATE_HOME:-${HOME}/.local/state}/hive/agent-cwd"
      mkdir -p "$HIVE_AGENT_CWD"
      # HIVE_AGENT_CACHE_DIR is exported BEFORE the permission flags resolve:
      # claude_family_local_perm_flag_shell grants it as a sandbox write root
      # (#6100), so it has to be in the environment when that function runs.
      # What it is for is with the toolchain exports below.
      export HIVE_AGENT_CACHE_DIR="${XDG_CACHE_HOME:-${HOME}/.cache}/hive/agent-build"
      mkdir -p "$HIVE_AGENT_CACHE_DIR"
      source "${SCRIPT_DIR}/../config/backends.conf" 2>/dev/null || true
      source "${SCRIPT_DIR}/lib/git-identity.sh"
      CMD=$(backend_binary "$BACKEND" 2>/dev/null || echo "$BACKEND")
      # _shell variant: this flag string is pasted into a tmux send-keys shell
      # line below, and the claude deny list (#4938) contains (),* — raw, they
      # are shell syntax and the pane dies with `syntax error near token '('`
      # before the CLI ever starts. backend_perm_flag stays raw for argv
      # consumers (agent-launch.sh); see backends.conf.
      # PERM_ENV: VAR=value assignments the backend's posture needs; the
      # launch line puts them before the binary (opencode's deny-list).
      PERM_ENV=""
      case "$BACKEND" in
        claude|litellm)
          CLAUDE_ATTRIBUTION_SETTINGS=""
          if strip_ai_coauthors_enabled; then
            CLAUDE_ATTRIBUTION_SETTINGS="$HIVE_CLAUDE_NO_ATTRIBUTION_SETTINGS"
          fi
          PERM_FLAG=$(claude_family_local_perm_flag_shell "$CLAUDE_ATTRIBUTION_SETTINGS")
          ;;
        copilot)
          PERM_FLAG=$(copilot_local_perm_flag_shell)
          ;;
        opencode)
          # The deny-list is an environment assignment; it goes on the
          # launch line before the binary (PERM_ENV below), never after it.
          PERM_ENV=$(opencode_local_perm_env_shell)
          PERM_FLAG=$(opencode_local_perm_flag_shell)
          # opencode runs headless only: the relay has no pane classifier for
          # it, so an interactive tmux launch never reads as ready and no task
          # is ever sent. Headless, the relay starts `opencode run --auto` per
          # task with its own environment, so the deny-list is exported into
          # that environment (PERM_ENV is shell-quoted by
          # opencode_local_perm_env_shell, so eval restores the raw JSON).
          export CONTRIBUTOR_MODE=headless
          if [[ -n "$PERM_ENV" ]]; then
            eval "export $PERM_ENV"
          fi
          ;;
        muse)
          # muse has a real OS sandbox of its own (bubblewrap/seccomp on
          # Linux, seatbelt on macOS), ON by default — so local mode wires
          # that boundary rather than refusing to launch. See
          # muse_local_perm_flag_shell in backends.conf.
          if ! PERM_FLAG=$(muse_local_perm_flag_shell); then
            exit 1
          fi
          ;;
        codex)
          PERM_FLAG=$(backend_perm_flag_shell "$BACKEND" 2>/dev/null || echo "")
          ;;
        qwen|crush|droid|codewhale|kiro|grok|hermes|openclaw)
          # Headless-only and unconfined (see the unconfined block in
          # config/backends.conf): refuse local launch without the
          # per-backend opt-in, then run headless on the host binary.
          if ! PERM_FLAG=$(unconfined_local_perm_flag_shell "$BACKEND"); then
            exit 1
          fi
          export CONTRIBUTOR_MODE=headless
          ;;
        bob)
          # Deny-listed, not sandboxed (#24445): the host-state denials go into
          # the workspace .bob/settings.json plus a PreToolUse guard hook. The
          # install fails closed, so a launch without them is refused.
          bob_local_guard_install "$HIVE_AGENT_CWD" "$HIVE_WORKSPACE_DIR" || exit 1
          PERM_FLAG=$(backend_perm_flag_shell "$BACKEND" 2>/dev/null || echo "")
          ;;
        goose|agy|pi|aider|kilo|omp|openhands|omnigent|cline)
          # No sandbox, filesystem allowlist, or command deny-list exists for
          # any of these (see the "no confinement mechanism at all"
          # block in backends.conf) — refuse to launch unconfined by
          # default rather than silently grant full host access (#4918).
          if ! PERM_FLAG=$(unconfined_local_perm_flag_shell "$BACKEND"); then
            exit 1
          fi
          ;;
        *)
          PERM_FLAG=$(backend_perm_flag_shell "$BACKEND" 2>/dev/null || echo "")
          ;;
      esac

      if ! command -v "$CMD" &>/dev/null; then
        echo "ERROR: ${BACKEND} CLI not found. Install it first."
        exit 1
      fi

      # Claude Code hard-fails internally when its native sandbox cannot start.
      # Catch the ordinary Linux dependency failure before the relay connects,
      # so an operator gets an actionable error instead of a dead CLI pane.
      if [[ "$BACKEND" == "claude" || "$BACKEND" == "litellm" ]] \
          && ! _local_truthy "${HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX:-}" \
          && [[ "$(uname -s)" == "Linux" ]]; then
        for _SANDBOX_DEP in bwrap socat; do
          if ! command -v "$_SANDBOX_DEP" >/dev/null 2>&1; then
            echo "ERROR: Claude local confinement requires ${_SANDBOX_DEP}."
            echo "       Install bubblewrap and socat, use container mode, or explicitly"
            echo "       opt out only on an externally isolated/disposable host with:"
            echo "       HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX=1"
            exit 1
          fi
        done
        # Installed is not the same as usable (#14832). On Ubuntu the AppArmor
        # user-namespace restriction lets the sandbox start and then fails
        # every command it runs, so run one sandboxed no-op now, before the
        # relay connects and advertises readiness.
        if ! contributor_agent_exec hive_local_sandbox_preflight "$BACKEND"; then
          exit 1
        fi
      fi

      # LiteLLM: point Claude Code at the contributor's own proxy.
      # Claude consumes the inference key, never the relay's model-info key.
      LITELLM_ENV=""
      if [[ "$BACKEND" == "litellm" ]]; then
        if [[ -z "${HIVE_LITELLM_ENDPOINT:-}" ]]; then
          echo "ERROR: HIVE_LITELLM_ENDPOINT not set. Run: just contribute-setup litellm"
          exit 1
        fi
        export ANTHROPIC_BASE_URL="$HIVE_LITELLM_ENDPOINT"
        contributor_agent_warn_litellm_key
        LITELLM_ENV="ANTHROPIC_BASE_URL=$(printf %q "$ANTHROPIC_BASE_URL")"
        if [[ -n "${ANTHROPIC_API_KEY:-}" ]]; then
          LITELLM_ENV="${LITELLM_ENV} ANTHROPIC_API_KEY=$(printf %q "$ANTHROPIC_API_KEY")"
        fi
        if [[ -n "${ANTHROPIC_AUTH_TOKEN:-}" ]]; then
          LITELLM_ENV="${LITELLM_ENV} ANTHROPIC_AUTH_TOKEN=$(printf %q "$ANTHROPIC_AUTH_TOKEN")"
        fi
        if [[ -n "${AGENT_MODEL:-}" ]]; then
          PERM_FLAG="${PERM_FLAG} --model ${AGENT_MODEL}"
        fi
      elif [[ "$BACKEND" == "pi" ]]; then
        # Same canonical selection used by the container entrypoint and every
        # relay restart. %q keeps model IDs with shell metacharacters one argv.
        PERM_FLAG="${PERM_FLAG:+${PERM_FLAG} }--model $(printf %q "$AGENT_MODEL")"
        if [[ "$AGENT_MODEL" == mlx/* ]]; then
          PERM_FLAG+=" --extension $(printf %q "{{justfile_directory()}}/bin/mlx-pi-extension.js")"
        fi
      fi

      # Model and effort, exactly as the relay's own launch builder would add
      # them (#16222). The relay reuses AGENT_LAUNCH_CMD verbatim on every
      # relaunch, so a flag missing here is missing for the whole session, and
      # the relay reports a model or effort to the hub only when this line
      # carries its flag. %q keeps model IDs with shell metacharacters one argv.
      SELECTION_FLAGS=$(backend_selection_flags_shell "$BACKEND" "${AGENT_MODEL:-}" "${AGENT_REASONING_EFFORT:-}")

      # Create tmux session with the CLI.
      #
      # The launch command CDs into the repo first. That is not belt-and-braces:
      # a long-lived tmux server keeps its own working directory, and when that
      # directory is deleted (here: a nested clone's v2/pkg/agent, orphaned when
      # the repo renamed v2/ -> src/) every pane the server forks inherits the
      # dead cwd. The pane's shell says so — "shell-init: error retrieving
      # current directory" — and a backend that requires a resolvable cwd then
      # dies seconds after its first task. agy exits 2 that way; claude, codex
      # and goose happen to tolerate it, which is why this hid for so long.
      #
      # -c is NOT sufficient on its own: on a server whose own cwd is gone,
      # `tmux new-session -c <valid path>` still forks the pane into the deleted
      # directory (verified against tmux on Fedora 44). It is passed anyway
      # because it IS correct on a healthy server; the cd is what carries the
      # fix.
      # ...but that cd must NOT land in this repo. In local mode $PWD is the hive
      # checkout the relay was launched from — which is also a clone of the repo
      # the agent is assigned to work on. The assignment prompt says to reuse an
      # existing clone rather than re-fork ("if that directory already has a
      # clone from a prior task, 'cd' into it"), so an agent that starts there
      # reasonably concludes it is already in its checkout and works in place.
      #
      # Observed live on kubestellar/hive#4167 with HIVE_WORKSPACE_DIR correctly
      # set and its directory present: agy never ran `gh repo fork` at all, and
      # edited the relay's own source tree instead. An earlier task branch-
      # switched the checkout out from under the running relay.
      #
      # The container entrypoint does not have this problem: it roots the
      # session at the workspace and launches the CLI from a dedicated
      # directory (bin/contributor-agent.sh). Mirror that here so both paths
      # agree. That directory also satisfies the #4046 constraint above —
      # nothing in the task lifecycle deletes or recreates it, unlike the
      # workspace subtree the agent clones into.
      #
      # It is deliberately NOT $HOME, and local mode is why. In a container
      # $HOME is /home/dev inside an ephemeral image with three read-only
      # mounts; on the host it is the user's real home, holding .ssh, .gnupg
      # and the contributor's own registration token in
      # .config/hive/contributor.env. The agent runs unattended with its
      # backend's skip-permissions flag, so its cwd is where every relative
      # `ls`, `grep -r` and relative write lands. cwd is not a boundary — the
      # process runs as the user regardless — but an empty dedicated directory
      # costs nothing and keeps the default blast radius off the user's home.
      # (HIVE_AGENT_CWD itself is exported above, before the permission flags
      # resolve, because the Claude local sandbox grants it as a write root.)
      # Point every compiled toolchain at the granted cache root (#6100), so a
      # sandboxed agent never reaches a default under $HOME. Prefixed onto the
      # launch line as VAR=value assignments, the same shape LITELLM_ENV
      # already uses -- rather than relying on `export` reaching the pane,
      # because the agent is started through `tmux send-keys` and a tmux server
      # that is already running does not necessarily carry this shell's
      # environment into a new session.
      #
      # TMPDIR and GOTMPDIR are here for the same reason as the caches: on an
      # image-based host /tmp is a small tmpfs and /var/tmp is read-only to the
      # sandbox, so a build's scratch data has nowhere else to go.
      mkdir -p "$HIVE_AGENT_CACHE_DIR"/{go-build,go-mod,ccache,tmp}
      # HIVE_WORKSPACE_DIR travels on the launch line for EXACTLY the reason the
      # paragraph above gives, and it is the variable that reason was written
      # about (#6707). It is exported near the top of this recipe, and that
      # export reaches the pane only when `tmux new-session` has to START a
      # server. Run the recipe from inside tmux -- a normal way to run a
      # long-lived contributor -- and new-session JOINS the running server
      # instead, so the pane inherits that server's environment, which predates
      # the export. `-c "$HIVE_WORKSPACE_DIR"` below sets the pane's working
      # DIRECTORY, not its environment, so it does not cover this.
      #
      # What that cost: the hub's task prompt tells the agent to clone into
      # `$HIVE_WORKSPACE_DIR/<owner>/<repo>`. Unset, that expands to
      # `/<owner>/<repo>` -- filesystem root -- and `gh repo fork --clone` dies
      # with "could not create leading directories ... Read-only file system",
      # after the fork has already been created. Observed on a local-mode codex
      # contributor; container mode is unaffected because contributor-agent.sh
      # exports it and starts that container's own tmux server in the same
      # process.
      BUILD_CACHE_ENV="HIVE_WORKSPACE_DIR=$(printf %q "$HIVE_WORKSPACE_DIR")"
      contributor_agent_record_prs
      # PATH travels on the launch line for the same reason, so the agent finds
      # hive-doctor-file when the recipe put its cache dir on PATH above. Not
      # `tmux new-session -e`: that needs tmux 3.2, and under `set -e` an older
      # tmux (Debian 11, RHEL 8) would abort every native launch.
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV PATH=$(printf %q "$PATH")"
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV GOCACHE=$(printf %q "$HIVE_AGENT_CACHE_DIR/go-build")"
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV GOMODCACHE=$(printf %q "$HIVE_AGENT_CACHE_DIR/go-mod")"
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV GOTMPDIR=$(printf %q "$HIVE_AGENT_CACHE_DIR/tmp")"
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV TMPDIR=$(printf %q "$HIVE_AGENT_CACHE_DIR/tmp")"
      BUILD_CACHE_ENV="$BUILD_CACHE_ENV CCACHE_DIR=$(printf %q "$HIVE_AGENT_CACHE_DIR/ccache")"
      # Commit identity (hivecommons/hive#22728). Container mode sets one in the
      # container's own global git config; local mode must not touch the host's,
      # and used to set none, so on a host without user.name/user.email every
      # task's first commit failed and the agent improvised an author and DCO
      # sign-off. Give it the authenticated account's GitHub noreply identity
      # through GIT_AUTHOR_*/GIT_COMMITTER_*, on the launch line for the pane
      # (same reason as above) and exported for the relay's headless children.
      # Fields the host already configures are left alone.
      read -r _GH_ID _GH_LOGIN < <(gh api user --jq '"\(.id) \(.login)"' 2>/dev/null || true) || true
      GIT_IDENTITY_SET=""
      while IFS= read -r _kv; do
        [[ -n "$_kv" ]] || continue
        export "$_kv"
        BUILD_CACHE_ENV="$BUILD_CACHE_ENV ${_kv%%=*}=$(printf %q "${_kv#*=}")"
        GIT_IDENTITY_SET=1
      done < <(local_git_identity_vars "$HIVE_WORKSPACE_DIR" "${_GH_ID:-}" "${_GH_LOGIN:-}")
      if [[ -n "$GIT_IDENTITY_SET" ]]; then
        echo "Git identity: ${GIT_AUTHOR_NAME:-$(git -C "$HIVE_WORKSPACE_DIR" config --get user.name 2>/dev/null)} <${GIT_AUTHOR_EMAIL:-$(git -C "$HIVE_WORKSPACE_DIR" config --get user.email 2>/dev/null)}>"
      elif [[ -z "$(git -C "$HIVE_WORKSPACE_DIR" config --get user.email 2>/dev/null)" && -z "${GIT_AUTHOR_EMAIL:-}" ]]; then
        echo "WARNING: no git identity configured and the GitHub account could not be read (gh api user); the agent's commits will fail until user.name/user.email are set." >&2
      fi
      # Commit sign-off (hivecommons/hive#26730). Local mode has no container
      # to put a commit-msg hook in and must not touch the host's git config,
      # so the worker git hooks travel the same way as the identity above: as
      # GIT_CONFIG_* variables on the launch line and exported for the relay's
      # headless children. They remove a tool's or a model's Signed-off-by at
      # commit time, refuse a push that still carries one, and then run the
      # repository's own hooks.
      if _HOOK_ENV="$(agent_git_hooks_env "${SCRIPT_DIR}/lib/agent-git-hook.sh" "$HIVE_AGENT_CACHE_DIR/git-hooks")"; then
        while IFS= read -r _kv; do
          [[ -n "$_kv" ]] || continue
          export "$_kv"
          BUILD_CACHE_ENV="$BUILD_CACHE_ENV ${_kv%%=*}=$(printf %q "${_kv#*=}")"
        done <<< "$_HOOK_ENV"
      else
        echo "WARNING: the worker git hooks could not be installed; a model's Signed-off-by will not be removed (hivecommons/hive#26730)." >&2
      fi
      export AGENT_LAUNCH_CMD="${LITELLM_ENV:+$LITELLM_ENV }${BUILD_CACHE_ENV}${PERM_ENV:+ $PERM_ENV} $CMD${PERM_FLAG:+ $PERM_FLAG}${SELECTION_FLAGS:+ $SELECTION_FLAGS}"

      if [[ "$BACKEND" != "cline" && "${CONTRIBUTOR_MODE:-}" != "headless" ]] && ! contributor_agent_require_tmux; then
        exit 1
      fi

      # Registered before anything long-lived is forked below (knowledge
      # refresh, tmux session, quota publisher, relay); the PID variables it
      # reads are filled in as each one starts.
      cleanup() {
        echo "Shutting down..."
        [[ -n "${RELAY_PID:-}" ]] && kill "$RELAY_PID" 2>/dev/null || true
        # Starts and stops with the contributor (#10299): a surviving publisher
        # keeps refreshing this pool's presence marker and tells the next relay
        # a reading is coming that nothing will write.
        [[ -n "${QUOTA_PUBLISHER_PID:-}" ]] && kill "$QUOTA_PUBLISHER_PID" 2>/dev/null || true
        [[ -n "${KNOWLEDGE_REFRESH_PID:-}" ]] && kill "$KNOWLEDGE_REFRESH_PID" 2>/dev/null || true
        tmux kill-session -t "=$TMUX_SESSION" 2>/dev/null || true
        contributor_agent_clear_prs
        exit 0
      }
      trap cleanup SIGTERM SIGINT EXIT

      # The relay reads ${HIVE_AGENT_MD:-$HOME/agent.md} and reports a
      # knowledge error when it is missing (#14521). Only the container
      # entrypoint used to fetch the export, so local mode never wrote it. Use
      # the same fetch + 10-minute refresh as bin/contributor-agent.sh; if the
      # hub cannot serve it the file stays absent and the relay says so.
      #
      # This runs BEFORE the CLI is started in tmux, and the export is linked
      # under the backend's context filenames (CLAUDE.md, AGENTS.md, ...) in
      # HIVE_AGENT_CWD -- the directory the CLI is launched from -- so the
      # knowledge is actually read at startup. The container links into $HOME;
      # here $HOME is the user's real home, which these links must not touch.
      export HIVE_AGENT_MD="${HIVE_AGENT_MD:-${HOME}/agent.md}"
      source "${SCRIPT_DIR}/lib/knowledge-export.sh"
      knowledge_export_sync_start "$HIVE_AGENT_MD"
      link_backend_knowledge "$BACKEND" "$HIVE_AGENT_MD" "$HIVE_AGENT_CWD"

      # Headless backends (cline, opencode, or CONTRIBUTOR_MODE=headless) get no
      # pane: the relay runs one CLI process per task and never reads tmux.
      if [[ "$BACKEND" != "cline" && "${CONTRIBUTOR_MODE:-}" != "headless" ]]; then
      # "=name" targets match exactly ("=name:" for pane commands). A bare name
      # falls back to a prefix match, so hive-acme could hit hive-acme-2.
      tmux kill-session -t "=$TMUX_SESSION" 2>/dev/null || true
      contributor_agent_tmux_new_session -d -s "$TMUX_SESSION" -x 200 -y 50 -c "$HIVE_WORKSPACE_DIR"
      tmux send-keys -t "=${TMUX_SESSION}:" "$(contributor_agent_pane_command "$HIVE_AGENT_CWD" "$AGENT_LAUNCH_CMD")" Enter

      # Surface a poisoned tmux server rather than letting the backend die a
      # silent, unexplained death 30 seconds into its first task.
      PANE_PATH="$(tmux display-message -p -t "=${TMUX_SESSION}:" '#{pane_current_path}' 2>/dev/null || echo '')"
      case "$PANE_PATH" in
        *"(deleted)"|"")
          echo "WARNING: this tmux server's working directory no longer exists (pane reports: ${PANE_PATH:-unknown})." >&2
          echo "         The cd above works around it, but panes you open by hand will start in a dead directory." >&2
          echo "         Fix it for good with: tmux kill-server   (ends all tmux sessions, then rerun this recipe)" >&2
          ;;
      esac
      fi

      # Start the relay
      export HIVE_AGENT_SESSION="$TMUX_SESSION"
      export HIVE_CONTRIBUTOR_MODE=true
      export HIVE_CONTRIBUTOR_CLI="$BACKEND"
      export NODE_PATH="${NODE_PATH:-$(pwd)/node_modules}"
      echo "Starting relay + ${BACKEND} in tmux session '${TMUX_SESSION}'..."

      # Publish this contributor's quota readings (hivecommons/hive#10299).
      # Local mode runs no `hive` process either, so without this the relay's
      # quota guard has no reading source and admits work blind. The binary
      # decides for itself whether to publish (opt-out, guard off, configured
      # external reading source, unsupported backend) and explains itself when
      # it does not. Opt out with HIVE_CONTRIBUTOR_QUOTA_PUBLISH=0.
      #
      # Prefer an installed binary; otherwise build it from this checkout when a
      # Go toolchain is available. A host with neither keeps the previous
      # no-publisher behaviour, with a note saying so — local mode must never
      # fail to launch over quota publishing.
      QUOTA_PUBLISHER_PID=""
      QUOTA_PUBLISHER_BIN="$(command -v hive-quota-publisher 2>/dev/null || true)"
      if [[ -z "$QUOTA_PUBLISHER_BIN" ]] && command -v go >/dev/null 2>&1; then
        QUOTA_PUBLISHER_BIN="${XDG_CACHE_HOME:-${HOME}/.cache}/hive/hive-quota-publisher"
        mkdir -p "$(dirname "$QUOTA_PUBLISHER_BIN")"
        if ! (cd "$(dirname "$SCRIPT_DIR")/src" && go build -o "$QUOTA_PUBLISHER_BIN" ./cmd/hive-quota-publisher) 2>/dev/null; then
          QUOTA_PUBLISHER_BIN=""
        fi
      fi
      if [[ -n "$QUOTA_PUBLISHER_BIN" ]]; then
        "$QUOTA_PUBLISHER_BIN" &
        QUOTA_PUBLISHER_PID=$!
      else
        echo "NOTE: no hive-quota-publisher binary and no Go toolchain — the quota guard has no reading source."
        echo "      See src/docs/contributor-relay.md → 'How the reading reaches the guard'."
      fi

      # Per-instance relay watch log: the relay mirrors its output to
      # HIVE_RELAY_LOG_FILE, and the mirror TRUNCATES the file on open, so two
      # instances sharing one path would interleave into one file and each
      # restart would wipe it. A value already in the environment wins (a
      # launcher running several relays exports one path per instance); the
      # default is the per-instance name that pairs with the pid record handed
      # to the relay above: contributor-relay.log for the default instance,
      # contributor-relay.<instance>.log for a named one.
      export HIVE_RELAY_LOG_FILE="$(hive_relay_log_file)"
      node "$RELAY" &
      RELAY_PID=$!
      {
      echo ""
      echo "✓ Contributor running in local mode."
      if [[ "${CONTRIBUTOR_MODE:-}" == "headless" ]]; then
        echo "  CLI:    $CMD (headless: no tmux session)"
      else
        echo "  CLI:    $CMD (tmux session: $TMUX_SESSION)"
      fi
      echo "  Relay:  PID $RELAY_PID"
      echo "  Watch it: just contribute-watch"
      if [[ -n "$QUOTA_PUBLISHER_PID" ]]; then
        echo "  Quota:  publisher PID $QUOTA_PUBLISHER_PID (HIVE_CONTRIBUTOR_QUOTA_PUBLISH=0 to opt out)"
      fi
      if [[ "${CONTRIBUTOR_MODE:-}" != "headless" ]]; then
        echo "  Attach: tmux attach -t $TMUX_SESSION"
      fi
      echo ""
      echo "Relay logs:"
      } | _console_launcher
      wait "$RELAY_PID"
    else
      # ── Container mode: stop existing, start fresh ──
      # Resolve the container runtime: HIVE_CONTAINER_RUNTIME wins, else
      # docker, else podman. Podman gets --userns=keep-id (rootless UID
      # mapping so the container's dev user can read the mounted configs)
      # and SELinux-friendly volume labels (,Z).
      #
      # Posture (#2535, Option B — this is a documentation note, the
      # detect order below is UNCHANGED): when both engines are present,
      # Docker wins by discovery order, not by isolation posture. Docker's
      # daemon here runs rootful — docker-group membership is effectively
      # root on the host. Podman here runs rootless, in a user namespace.
      # A contributor who wants rootless-by-default should set
      # HIVE_CONTAINER_RUNTIME=podman explicitly; the page selector does
      # the same. Rootless Podman handling is exercised by hand, not yet
      # by CI — see src/docs/podman-rootless-ci.md (#2535 Option C) for the
      # test-intent seam. We are deliberately NOT re-ordering this detect
      # to prefer Podman (that's Option A) until that CI coverage exists.
      RUNTIME="{{container_runtime}}"
      if [[ "$KRUN_MODE" == "true" ]]; then
        # krun runs only under rootless podman. This branch picks podman
        # before the docker-first detection below, which stays unchanged for
        # everyone who did not ask for krun.
        KRUN_REQUESTED_RUNTIME="${RUNTIME:-${HIVE_CONTAINER_RUNTIME:-}}"
        if [[ -n "$KRUN_REQUESTED_RUNTIME" && "$KRUN_REQUESTED_RUNTIME" != "podman" ]]; then
          echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) runs only under rootless podman,"
          echo "  but HIVE_CONTAINER_RUNTIME=${KRUN_REQUESTED_RUNTIME}. Unset it or set it to podman."
          exit 1
        fi
        if ! command -v podman >/dev/null 2>&1; then
          echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) needs rootless podman, and podman is not installed."
          exit 1
        fi
        RUNTIME=podman
        KRUN_ROOTLESS="$(podman info --format '{{ "{{" }}.Host.Security.Rootless{{ "}}" }}' 2>/dev/null || true)"
        if [[ "$KRUN_ROOTLESS" != "true" ]]; then
          echo "ERROR: krun mode (HIVE_CONTAINER_OCI_RUNTIME=krun) runs only under rootless podman,"
          echo "  but podman reports Rootless=${KRUN_ROOTLESS:-unknown} (rootful podman, or podman info failed)."
          echo "  Run as an unprivileged user without sudo."
          exit 1
        fi
      fi
      if [[ -z "$RUNTIME" ]]; then
        if command -v docker >/dev/null 2>&1; then RUNTIME=docker
        elif command -v podman >/dev/null 2>&1; then RUNTIME=podman
        else
          echo "ERROR: no container runtime found. Install docker or podman,"
          echo "set HIVE_CONTAINER_RUNTIME, or run: just contribute-hive <cli> local"
          exit 1
        fi
      fi
      # #28179: a relay's previous container may still be on its way out
      # (`relay stop` or Ctrl-C, then a start at once), and its name is not
      # free until the runtime has removed it. Wait for that, bounded, here:
      # before anything is staged and before the EXIT trap below exists, which
      # force-removes the name and so must not run while another container
      # holds it. One that is not running and outlived the wait was left behind
      # (a killed launcher, a reboot): `rm` without -f clears it, and the
      # runtime refuses that for a running container. Keep in step with
      # waitForContainerName in src/pkg/hivectl/relay_launch.go.
      NAME_WAIT_SECONDS=30
      container_name_status() {
        local status
        status="$("$RUNTIME" container inspect -f '{{ "{{" }}.State.Status{{ "}}" }}' "$1" 2>/dev/null)" || return 0
        case "$status" in
          created|configured|initialized|running|paused|restarting|stopping|stopped|exited|removing|dead) echo "$status" ;;
        esac
      }
      wait_for_container_name() {
        local name="$1" status waited=0
        status="$(container_name_status "$name")"
        [[ -n "$status" ]] || return 0
        echo "Waiting up to ${NAME_WAIT_SECONDS}s for the previous container ${name} (${status}) to be removed..."
        while (( waited < NAME_WAIT_SECONDS )); do
          sleep 1
          waited=$((waited + 1))
          status="$(container_name_status "$name")"
          [[ -n "$status" ]] || return 0
        done
        case "$status" in
          created|configured|initialized|stopped|exited|dead)
            if [[ "${HIVE_KEEP_CONTAINER:-}" != "true" ]] && "$RUNTIME" rm "$name" >/dev/null 2>&1; then
              echo "Removed the stopped container ${name} left by an earlier run."
              return 0
            fi
            ;;
        esac
        echo "ERROR: the container name ${name} is still taken by a container in state '${status}' after ${NAME_WAIT_SECONDS}s," >&2
        echo "  so a new one cannot start. If it is this relay, stop it first; if it is a leftover," >&2
        echo "  remove it with: ${RUNTIME} rm ${name}" >&2
        exit 1
      }
      # Only a named instance reuses its container name.
      if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" ]]; then
        wait_for_container_name "hive-contributor-${HIVE_CONTRIBUTOR_INSTANCE}"
      fi
      RUNTIME_FLAGS=""
      # Keep the default local-container envelope aligned with contribute-k8s.
      # --memory-swap is the combined RAM+swap ceiling in Docker and Podman;
      # setting it equal to --memory prevents a contributor from spilling an
      # additional limit's worth into host swap (especially harmful with zram).
      # Arrays preserve an operator-supplied value as one runtime argument.
      CONTAINER_MEMORY="${HIVE_CONTAINER_MEMORY:-{{contributor_memory_limit_gib}}g}"
      CONTAINER_CPUS="${HIVE_CONTAINER_CPUS:-{{contributor_cpu_limit}}}"
      RESOURCE_FLAGS=()
      if [[ "$CONTAINER_MEMORY" != "none" && "$CONTAINER_MEMORY" != "0" ]]; then
        RESOURCE_FLAGS+=(
          --memory "${CONTAINER_MEMORY}"
          --memory-swap "${CONTAINER_MEMORY}"
        )
      fi
      if [[ "$CONTAINER_CPUS" != "none" && "$CONTAINER_CPUS" != "0" ]]; then
        RESOURCE_FLAGS+=(--cpus "${CONTAINER_CPUS}")
      fi
      VOLSUF=""      # volume-option suffix for read-write mounts
      ROSUF=":ro"    # volume-option suffix for read-only mounts
      # SECURITY (H6 / CWE-668): the contributor container runs a hub-driven,
      # bypass-permissions agent. It must NOT share the host network and must
      # NOT be able to write back into the contributor's real host CLI configs
      # (~/.claude, ~/.copilot, ~/.config/goose, ~/.codex, ~/.pi) — a poisoned
      # agent could otherwise plant MCP/hook config there and get code execution
      # on the contributor's HOST at their next CLI run.
      #
      # Networking: the relay only dials OUT (hub + GitHub + optional LiteLLM),
      # so the default bridge network is sufficient. No host networking —
      # with one narrow exception for the pi backend (see the pi) case below),
      # which needs host networking to discover the host-local LLM server,
      # and the same exception for omp only when its primary model is served
      # on this host (see the omp) case below).
      NET_FLAGS=""
      if [[ "$RUNTIME" == "podman" ]]; then
        # keep-id must be pinned to the image's dev user (UID/GID 1000):
        # bare keep-id maps the host UID straight through, so any host UID
        # other than 1000 (e.g. Fedora CoreOS first users are 1001) leaves
        # the 0600 bind-mounted contributor.env unreadable inside (#6771).
        RUNTIME_FLAGS="--userns=keep-id:uid=1000,gid=1000"
        VOLSUF=":Z"
        ROSUF=":ro,Z"
        # podman machine on macOS has no host networking (host = the VM,
        # not the Mac). The relay only dials out, so the default network
        # works; reach a localhost LiteLLM proxy via host.containers.internal.
      fi
      KRUN_GUEST_KERNEL=""
      KRUN_RAM_MIB=""
      KRUN_CPUS=""
      KRUN_NESTED=""
      # Only krun mode fills this (#12200); a plain launch passes nothing new.
      KRUN_ENV_ARGS=()
      if [[ "$KRUN_MODE" == "true" ]]; then
        # VM sizing. crun's krun handler takes guest RAM from krun.ram_mib,
        # else the whole OCI memory limit; a guest given the whole limit was
        # OOM-killed by the host once its page cache filled (#12198 spike),
        # so the guest gets 75% and the rest is VMM headroom. vCPUs come from
        # krun.cpus, else every host CPU (capped at 16); --cpus alone is only
        # a cgroup quota on the VMM.
        if [[ "$CONTAINER_MEMORY" != "none" && "$CONTAINER_MEMORY" != "0" ]]; then
          KRUN_RAM_MIB="$(awk -v v="$CONTAINER_MEMORY" 'BEGIN {
            if (!match(v, /^[0-9]+(\.[0-9]+)?/)) exit 1
            n = substr(v, 1, RLENGTH) + 0; u = tolower(substr(v, RLENGTH + 1))
            if (u == "" || u == "b") m = 1 / 1048576
            else if (u == "k" || u == "kb" || u == "kib") m = 1 / 1024
            else if (u == "m" || u == "mb" || u == "mib") m = 1
            else if (u == "g" || u == "gb" || u == "gib") m = 1024
            else if (u == "t" || u == "tb" || u == "tib") m = 1048576
            else exit 1
            r = int(n * m * 3 / 4)
            if (r < 1) exit 1
            print r
          }')" || {
            echo "ERROR: krun mode cannot size the microVM from HIVE_CONTAINER_MEMORY=${CONTAINER_MEMORY}."
            echo "  Use a size such as 4g or 4096m, or none/0 for krun's 1 GiB default."
            exit 1
          }
          RUNTIME_FLAGS+=" --annotation krun.ram_mib=${KRUN_RAM_MIB}"
        fi
        if [[ "$CONTAINER_CPUS" != "none" && "$CONTAINER_CPUS" != "0" ]]; then
          if [[ ! "$CONTAINER_CPUS" =~ ^([0-9]+(\.[0-9]*)?|\.[0-9]+)$ ]] \
            || ! KRUN_CPUS="$(awk -v v="$CONTAINER_CPUS" 'BEGIN {
              n = v + 0; if (n <= 0) exit 1
              c = int(n); if (c < n) c++
              if (c < 1) c = 1; if (c > 16) c = 16
              print c
            }')"; then
            echo "ERROR: krun mode needs HIVE_CONTAINER_CPUS to be none, 0 or a positive number;"
            echo "  got '${CONTAINER_CPUS}'."
            exit 1
          fi
          RUNTIME_FLAGS+=" --annotation krun.cpus=${KRUN_CPUS}"
        fi
        # --runtime krun (not the run.oci.handler annotation) is what makes
        # podman apply the container_kvm_t SELinux label.
        RUNTIME_FLAGS+=" --runtime krun"
        # Interactive krun mode (#12202): the krun handler refuses exec, so the
        # session is reached through the VM console. Keep stdin open and give
        # the container a TTY so `podman attach` reaches it.
        if [[ "${CONTRIBUTOR_MODE:-}" != "headless" ]]; then
          RUNTIME_FLAGS+=" --interactive --tty"
        fi
        if ! podman --runtime=krun info >/dev/null 2>&1; then
          echo "ERROR: krun preflight failed: podman cannot resolve the 'krun' OCI runtime."
          echo "  'podman --runtime=krun info' failed. Install crun with krun support (Fedora: dnf install crun-krun)"
          echo "  and make sure 'krun' is registered in containers.conf. No container was started."
          exit 1
        fi
        # Open the device read-write as this user: group membership alone is
        # not enough when an ACL or SELinux denies the open (crun#1894).
        KRUN_KVM_DEVICE="${HIVE_KRUN_KVM_DEVICE:-/dev/kvm}"
        if [[ ! -e "$KRUN_KVM_DEVICE" ]] || ! ( exec 3<>"$KRUN_KVM_DEVICE" ) 2>/dev/null; then
          echo "ERROR: krun preflight failed: cannot open ${KRUN_KVM_DEVICE} for reading and writing as $(id -un 2>/dev/null || echo 'this user')."
          echo "  krun needs hardware virtualisation. Check that KVM is enabled and that this user may"
          echo "  open ${KRUN_KVM_DEVICE} (usually the 'kvm' group; log in again after joining it)."
          echo "  No container was started."
          exit 1
        fi
        if command -v systemd-detect-virt >/dev/null 2>&1; then
          KRUN_NESTED="$(systemd-detect-virt --vm 2>/dev/null || true)"
          if [[ "$KRUN_NESTED" == "none" ]]; then KRUN_NESTED=""; fi
        fi
      fi
      # Rootless Docker (#19076): the daemon runs in a user namespace where the
      # host user is container root and the image's `dev` user (uid 1000) is an
      # unmapped sub-uid, so the host-owned 0600 contributor.env (and the config
      # dir) are unreadable/unwritable inside. Docker has no keep-id, so the
      # bind sources are staged and chowned to uid 1000 through the userns
      # (see rootless_stage_owner below) instead of widening any file mode.
      DOCKER_ROOTLESS=""
      CONFIG_MOUNT_SRC="{{config_dir}}"
      GH_MOUNT_SRC="${HOME}/.config/gh"
      GH_STAGE=""
      GH_SIGNIN_MOUNT_ARGS=()
      ROOTLESS_STAGES=()
      if [[ "$RUNTIME" == "docker" ]] \
         && "$RUNTIME" info --format '{{ "{{" }}.SecurityOptions{{ "}}" }}' 2>/dev/null | grep -q 'name=rootless'; then
        DOCKER_ROOTLESS=1
      fi
      # Contributor image bookkeeping (#21924). The pull replaces the tag, so
      # the image it pointed at is left untagged in the store on every launch.
      # Record that ID first, then after a successful pull have the helper
      # remove the superseded image and sweep only the Hive-owned IDs it
      # recorded earlier. The removal never forces: an image used by any
      # container (this agent or another) or referenced by another tag is kept.
      # Sourcing and bookkeeping failures are ignored — cleanup must never
      # block or fail a launch.
      CONTRIBUTOR_IMAGE_OLD_ID=""
      if source "{{justfile_directory()}}/bin/hive-contributor-image.sh" 2>/dev/null; then
        CONTRIBUTOR_IMAGE_OLD_ID="$(hive_contributor_image_id "$RUNTIME" "{{hive_image}}")"
      fi
      if [[ "${HIVE_SKIP_PULL:-}" != "true" ]]; then
        echo "Pulling {{hive_image}} (${RUNTIME})..."
        if "$RUNTIME" pull "{{hive_image}}" 2>/dev/null; then
          if declare -F hive_contributor_image_maintain >/dev/null 2>&1; then
            hive_contributor_image_maintain "$RUNTIME" "{{hive_image}}" "$CONTRIBUTOR_IMAGE_OLD_ID" || true
          fi
        else
          echo "Pull failed — using local image"
        fi
        echo ""
      elif declare -F hive_contributor_image_maintain >/dev/null 2>&1; then
        # No pull: still register the image in use and sweep stale Hive-owned
        # entries from earlier launches.
        hive_contributor_image_maintain "$RUNTIME" "{{hive_image}}" "" || true
      fi
      if [[ "$KRUN_MODE" == "true" ]]; then
        # Guest check in a FRESH throwaway krun container — never via exec
        # into an existing one, because exec runs outside the VM. The
        # entrypoint is overridden (it needs a registration token) and the
        # limits are the small fixed ones the #12198 spike ran.
        KRUN_HOST_KERNEL="$(uname -r)"
        if ! KRUN_SMOKE_OUT="$(podman run --rm --runtime krun \
            --memory 1g --memory-swap 1g --cpus 1 \
            --annotation krun.cpus=1 --annotation krun.ram_mib=768 \
            --entrypoint sh {{hive_image}} \
            -c 'uname -r; if test -e /.krun_config.json; then echo krun-marker-present; else echo krun-marker-absent; fi' 2>&1)"; then
          echo "ERROR: krun preflight failed: the smoke run of {{hive_image}} under krun failed."
          echo "${KRUN_SMOKE_OUT}" | sed 's/^/  /'
          echo "  The contributor was not started."
          exit 1
        fi
        KRUN_GUEST_KERNEL="$(printf '%s\n' "$KRUN_SMOKE_OUT" | head -n 1)"
        if [[ -z "$KRUN_GUEST_KERNEL" || "$KRUN_GUEST_KERNEL" == "$KRUN_HOST_KERNEL" ]]; then
          echo "ERROR: krun preflight failed: the smoke run reported kernel '${KRUN_GUEST_KERNEL}',"
          echo "  the same as the host's ('${KRUN_HOST_KERNEL}'), so it did not run in a microVM."
          echo "  The contributor was not started."
          exit 1
        fi
        if ! grep -qx 'krun-marker-present' <<<"$KRUN_SMOKE_OUT"; then
          echo "ERROR: krun preflight failed: the krun marker /.krun_config.json is absent in the"
          echo "  smoke run, so it did not run under krun. The contributor was not started."
          exit 1
        fi
        # #12200: the launcher, not the relay, names the isolation class; the
        # relay declares it to the hub as the display-only capability
        # isolation_class. The host's kernel release goes in too, so team
        # metadata keeps reporting the host's kernel rather than the guest's.
        KRUN_ENV_ARGS=(-e HIVE_ISOLATION_CLASS=microvm-krun -e "HIVE_TEAM_KERNEL_RELEASE=${KRUN_HOST_KERNEL}")
      fi
      # Mount CLI-specific config directories.
      #
      # SECURITY (H6 / CWE-668): we do NOT bind-mount the contributor's real
      # host CLI config dirs read-write. Instead we COPY each needed host
      # config into an ephemeral per-run staging directory and bind-mount THAT
      # read-write. The container gets a fully writable, working copy of the
      # CLI's credentials/config (session state, onboarding flags, goose
      # config.yaml, etc. can all be written), but any write — including a
      # malicious MCP/hook/settings injection by the bypass-permissions agent —
      # lands in the throwaway staging dir and is deleted on exit. The
      # contributor's real ~/.claude / ~/.copilot / ~/.config/goose / ~/.codex
      # / ~/.pi / ~/.omp on the host are never modified.
      #
      # The staging dir is created with 0700 perms and removed by the cleanup
      # trap alongside the container.
      CLI_STAGE="$(mktemp -d "${TMPDIR:-/tmp}/hive-cli-stage.XXXXXX")"
      chmod 700 "${CLI_STAGE}"
      # SECURITY: contributor.env and gh-auth.env are the two config files
      # this launcher later runs `source` on, on the HOST, at every launch —
      # so they are the two files a container must never be able to write.
      # The config dir mount below stays read-write on purpose (the relay's
      # state files — relay-status.json, the PID record, relay-activity.jsonl,
      # hubs-seen.json, relay-audit/ — are host-read data and must keep
      # flowing), but the env files are replaced, inside the container, with
      # staged copies: the real files then have no path and no inode in the
      # container, and a write to the mounted paths (including one made
      # through a hardlink, which a read-only bind mount would NOT stop) lands
      # in this throwaway directory and dies with the cleanup trap. The next
      # launch's `source` can therefore only ever run the bytes the
      # contributor or contribute-setup wrote.
      ENV_STAGE="$(mktemp -d "${TMPDIR:-/tmp}/hive-env-stage.XXXXXX")"
      chmod 700 "${ENV_STAGE}"
      cp -p "{{config_dir}}/contributor.env" "${ENV_STAGE}/contributor.env" 2>/dev/null || true
      cp -p "{{config_dir}}/gh-auth.env" "${ENV_STAGE}/gh-auth.env" 2>/dev/null || true
      chmod 600 "${ENV_STAGE}/contributor.env" "${ENV_STAGE}/gh-auth.env" 2>/dev/null || true
      # stage_copy <host-src> <stage-subpath> : copy host config into staging
      # if it exists. Uses -a to preserve perms; failures are non-fatal so a
      # missing/unreadable source just yields an empty (fresh) config.
      stage_copy() {
        local src="$1" dst="${CLI_STAGE}/$2"
        if [ -e "$src" ]; then
          mkdir -p "$(dirname "$dst")"
          cp -a "$src" "$dst" 2>/dev/null || true
        fi
      }
      # stage_claude_home <host-~/.claude> <stage-dir> : stage ONLY the files
      # Claude Code needs to authenticate and run inside the container (#7836).
      #
      # ~/.claude is not just credentials. It holds every Claude Code transcript
      # the contributor has ever had on this machine (projects/*/*.jsonl), the
      # full prompt history (history.jsonl), the paste cache, file history,
      # plans, per-project memory and the contributor's private CLAUDE.md —
      # 137 MB on the reporting host, for a need of about 1 KB. Staging the
      # directory with stage_copy handed all of it to an agent whose job is to
      # run third-party repositories' test suites for real (#4918): any test
      # fixture could `cat ~/.claude/history.jsonl`. So this copies an
      # allowlist, file by file, and never a tree:
      #   .credentials.json — the OAuth token; the one file the container must
      #                       have, and exactly what the K8s path materializes
      #                       for itself (contributor-agent.sh, #5103). It is
      #                       staged WITHOUT its refresh token: see
      #                       claude_refreshless_login below (#22403)
      #   settings.json     — the contributor's own Claude Code configuration
      #                       (proxy env, model, permissions); no history in it
      # Claude Code recreates projects/, history.jsonl and the rest on first
      # run. A missing source or file is fine: the container starts from an
      # empty, writable ~/.claude and the #5088 credential gate says so. The
      # staged list is printed so the exposure is visible rather than silent.
      CLAUDE_STAGE_ALLOWLIST=".credentials.json settings.json"
      # claude_refreshless_login <host-credentials> <staged-credentials> writes
      # the container's copy of the Claude login: the claudeAiOauth block with
      # the access token, WITHOUT refreshToken and refreshTokenExpiresAt, and
      # nothing else from the file (#22403). It lives in
      # bin/claude-login-restage.sh, beside the watcher that re-stages a newer
      # host access token into the running container (#22412), so the launch
      # and every re-stage write the same refresh-less form.
      #
      # Claude's OAuth refresh token rotates: each refresh spends it and mints a
      # new one. A full copy made the host and the container two holders of one
      # single-use credential, so whichever side refreshed first silently
      # logged the other out: the host refreshed and 14 seconds later the
      # container's Claude Code failed its own refresh, emptied its credential
      # file and stopped mid-task at "Login expired". The host owns the login
      # and is its only refresh holder; the container only borrows the current
      # access token, so it has nothing to rotate and can never invalidate the
      # host's login (or another container's). This is the same rule hive-server
      # user sessions follow (sessionClaudeLogin, #18728).
      #
      # Fails closed: without jq, without the helper, or for a file that is not
      # a login with an access token, nothing is staged (and the #5088 gate
      # says so) rather than a copy that still carries the refresh token. jq's
      # output and errors never reach the terminal, so no token material is
      # printed.
      if ! source "{{justfile_directory()}}/bin/claude-login-restage.sh" 2>/dev/null; then
        claude_refreshless_login() { return 1; }
        claude_host_login_refreshable() { return 1; }
        claude_restage_watch() { return 0; }
      fi
      stage_claude_home() {
        local src="$1" dst="$2" f staged="" note=""
        mkdir -p "$dst"
        for f in ${CLAUDE_STAGE_ALLOWLIST}; do
          # -f, not -e: a directory named like an allowed file is not the file.
          [ -f "${src}/${f}" ] || continue
          if [ "$f" = ".credentials.json" ]; then
            if claude_refreshless_login "${src}/${f}" "${dst}/${f}"; then
              staged="${staged:+${staged} }${f}"
              note=" (access token only: the refresh token stays with the host login, #22403)"
            elif ! command -v jq >/dev/null 2>&1; then
              note=" (.credentials.json NOT staged: jq is needed to stage the login without its refresh token, #22403)"
            else
              note=" (.credentials.json NOT staged: it holds no Claude access token)"
            fi
          # cp -p keeps the file's mode.
          elif cp -p "${src}/${f}" "${dst}/${f}" 2>/dev/null; then
            staged="${staged:+${staged} }${f}"
          fi
        done
        echo "Staged:    ${staged:-nothing} from ${src}${note} (allowlist: ${CLAUDE_STAGE_ALLOWLIST}; transcripts, history and memory stay on the host)"
      }
      # claude_staged_credential_usable <path> : can the container authenticate
      # with the credential we just staged, without a human completing a login?
      #
      # Mirrors pkg/claude's ReadAccessToken rule: a claudeAiOauth block with a
      # non-empty accessToken, not past its expiresAt. An expired access token
      # is NOT usable here even when the host's file carries a refresh token:
      # the staged copy has no refresh token (claude_refreshless_login, #22403),
      # so the container cannot refresh it and would stop at "Login expired".
      # Running claude on the host refreshes the host's login; the next launch
      # stages the new access token.
      #
      # Without jq the check cannot run; stay silent rather than guess (without
      # jq nothing was staged, so the missing file already fails the check).
      # Expiry is compared in milliseconds (what Claude Code writes) built from
      # `date +%s` rather than %3N, which BSD/macOS date does not support.
      claude_staged_credential_usable() {
        local path="$1"
        [ -f "$path" ] || return 1
        command -v jq >/dev/null 2>&1 || return 0
        jq -e --argjson now "$(( $(date +%s) * 1000 ))" '.claudeAiOauth as $o | (($o.accessToken // "") != "") and ((($o.expiresAt // 0) == 0) or (($o.expiresAt // 0) >= $now))' "$path" >/dev/null 2>&1
      }
      # claude_host_login_refreshable <host-credentials> (in
      # bin/claude-login-restage.sh): the host holds a login whose access token
      # Claude Code on the host can refresh by itself (it carries a refresh
      # token). Only decides which remedy the #5088 gate names.
      CLI_MOUNTS=""
      CLI_ENV_ARGS=()
      case "${BACKEND}" in
        cline)
          if ! "${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --stage-config "${CLI_STAGE}/.cline"; then
            rm -rf "${CLI_STAGE}"
            exit 1
          fi
          CLINE_VOLUMESUF=":ro"
          if [[ -n "$VOLSUF" ]]; then CLINE_VOLUMESUF="${VOLSUF},ro"; fi
          CLI_MOUNTS="-v ${CLI_STAGE}/.cline:/home/dev/.cline${CLINE_VOLUMESUF}"
          ;;
        claude)
          # #7836: an allowlist of ~/.claude, never the directory — see
          # stage_claude_home above for what the directory would have carried.
          stage_claude_home "${HOME}/.claude" "${CLI_STAGE}/.claude"
          stage_copy "${HOME}/.config/claude-code" "claude-code"
          mkdir -p "${CLI_STAGE}/claude-code"
          CLI_MOUNTS="-v ${CLI_STAGE}/.claude:/home/dev/.claude${VOLSUF} -v ${CLI_STAGE}/claude-code:/home/dev/.config/claude-code${VOLSUF}"
          # #22403: tells the relay its Claude login is a borrowed access token
          # with no refresh token, so a login wall mid-task is reported as the
          # staged token expiring (remedy: re-run this launch, which re-stages
          # the host's current login) rather than as a generic expired login.
          CLI_ENV_ARGS=(-e HIVE_CLAUDE_LOGIN_STAGING=access-only)
          # #5088: say so when the staged credential cannot authenticate.
          #
          # The container gets a COPY of the credential (the allowlisted part
          # of ~/.claude, #7836) in an ephemeral staging dir that the cleanup
          # trap deletes on exit (see the H6/CWE-668 note above). That
          # containment is deliberate and stays. What it also does,
          # silently, is throw away a login performed INSIDE the container — so
          # a contributor whose host credential has expired reaches the CLI's
          # login menu, completes the whole browser flow, works for a session,
          # and is back at the login menu on the next run with nothing to show
          # for it. Reported in #5088 after exactly that sequence.
          #
          # Interactive: warn, and name the fix (log in on the HOST once, where
          # the credential persists). Headless: fail, because there is no human
          # to answer a login prompt and the pod would sit at it forever —
          # #2538's "never wait silently" rule.
          # ANTHROPIC_API_KEY is a complete alternative to the OAuth file: the
          # provider-env block below forwards it into the container with -e, so a
          # contributor authenticating that way needs no .credentials.json at all
          # and must never be warned — let alone hard-failed in headless mode,
          # which would refuse to start a run that would have worked. Checked here
          # rather than at the forwarding site because the headless refusal exits
          # long before that code is reached.
          if [[ -z "${ANTHROPIC_API_KEY:-}" ]] && ! claude_staged_credential_usable "${CLI_STAGE}/.claude/.credentials.json"; then
            # #22403: the container never gets the refresh token, so an expired
            # host access token is not usable in it even though Claude Code on
            # the host would refresh it silently. Name that cheaper remedy.
            CLAUDE_HOST_REFRESHABLE=false
            if claude_host_login_refreshable "${HOME}/.claude/.credentials.json"; then CLAUDE_HOST_REFRESHABLE=true; fi
            if [[ "${CONTRIBUTOR_MODE:-}" == "headless" ]]; then
              echo "ERROR: no usable Claude credential to stage into the container." >&2
              if [[ "$CLAUDE_HOST_REFRESHABLE" == "true" ]]; then
                echo "  The host's Claude access token has expired. The container is given" >&2
                echo "  the access token only, never the refresh token (#22403), so it cannot" >&2
                echo "  refresh it. Start claude on this host once (it refreshes the login" >&2
                echo "  by itself, no /login needed), quit it, then re-run this command." >&2
                echo "" >&2
              fi
              echo "  A headless run has no way to complete a login prompt, so it would" >&2
              echo "  sit at one indefinitely. Authenticate on this host first:" >&2
              echo "" >&2
              echo "      claude   # then /login, and quit once it reports you signed in" >&2
              echo "" >&2
              echo "  Then re-run this command." >&2
              # The staging dir already holds a copy of the credential, and the
              # cleanup trap that would remove it is not registered until just
              # before the container starts — exiting here without this rm would
              # leave that credential copy sitting in /tmp indefinitely.
              rm -rf "${CLI_STAGE}"
              exit 1
            fi
            echo "⚠  No usable Claude credential was staged into the container."
            echo ""
            if [[ "$CLAUDE_HOST_REFRESHABLE" == "true" ]]; then
              echo "    The host's Claude access token has expired. The container is given"
              echo "    the access token only, never the refresh token (#22403), so it cannot"
              echo "    refresh it. Quit this, start claude on the host once (it refreshes"
              echo "    the login by itself, no /login needed), then re-run this command."
              echo ""
            fi
            echo "    The CLI will come up at its login menu. You CAN log in there and it"
            echo "    will work — but only for this run: the container writes to a throwaway"
            echo "    ~/.claude that is deleted when this command exits (#5088), so"
            echo "    the next run starts from the login menu again."
            echo ""
            echo "    To log in once and keep it, quit this and run claude on the host:"
            echo ""
            echo "        claude   # then /login, and quit once it reports you signed in"
            echo ""
            echo "    then re-run: just contribute-hive ${BACKEND}"
            echo ""
          fi
          ;;
        copilot)
          if [ -d "${HOME}/.copilot" ]; then
            stage_copy "${HOME}/.copilot" ".copilot"
            # The MCP writer lock and its binding name the HOST directory and
            # lock inodes. Copied into the container they never match, so Copilot
            # rejects the lock and MCP never starts (#21895). Copilot recreates
            # both on launch.
            rm -f "${CLI_STAGE}/.copilot/.mcp-writer.binding" "${CLI_STAGE}/.copilot/.mcp-writer.lock"
            CLI_MOUNTS="-v ${CLI_STAGE}/.copilot:/home/dev/.copilot${VOLSUF}"
          fi
          ;;
        goose)
          # Always provide a writable goose config dir (the entrypoint may write
          # config.yaml on first run); seed it from the host copy if present.
          stage_copy "${HOME}/.config/goose" "goose"
          mkdir -p "${CLI_STAGE}/goose"
          CLI_MOUNTS="-v ${CLI_STAGE}/goose:/home/dev/.config/goose${VOLSUF}"
          ;;
        codex)
          if [ -d "${CODEX_HOME:-${HOME}/.codex}" ]; then
            stage_copy "${CODEX_HOME:-${HOME}/.codex}" ".codex"
            CLI_MOUNTS="-v ${CLI_STAGE}/.codex:/home/dev/.codex${VOLSUF}"
          fi
          ;;
        pi)
          if [[ "${AGENT_MODEL:-}" == mlx/* && "$(uname -s)" == "Darwin" && "$RUNTIME" != "docker" ]]; then
            echo "ERROR: MLX container mode on macOS requires Docker Desktop 4.34+ with host networking enabled."
            echo "  Podman machine host networking reaches its Linux VM, not the Mac's loopback MLX server."
            exit 1
          fi
          if [ -d "${HOME}/.pi" ]; then
            stage_copy "${HOME}/.pi" ".pi"
            # Keep only the selected provider's official auth/custom-provider
            # entries in the ephemeral copy. The agent must not inherit keys for
            # every provider merely because the host is signed into them.
            node bin/pi-backend.js --stage "${AGENT_MODEL}" "${CLI_STAGE}/.pi"
            CLI_MOUNTS="-v ${CLI_STAGE}/.pi:/home/dev/.pi${VOLSUF}"
          fi
          # SECURITY (H6 / CWE-668) EXCEPTION: pi gets host networking (omp
          # gets it too, but only for a model served on this host; see omp).
          # The lemonade-pi-plugin discovers host-local LLM models via a UDP
          # beacon on port 13305 and HTTP fallbacks on localhost:8000/1234/
          # 9000/8080. Under bridge networking, "localhost" inside the
          # container is the container itself, so discovery fails with
          # "No models available". Host networking lets the plugin reach the
          # LLM server running on the contributor's host. The H6 protection
          # that matters — never letting the container write into the
          # contributor's real host CLI configs — is unaffected: ~/.pi is
          # still copied into an ephemeral staging dir (above) that is
          # destroyed in cleanup_container, so a poisoned agent still cannot
          # plant config on the host.
          NET_FLAGS="--network host"
          ;;
        omp)
          # #7678: before this case existed nothing reached /home/dev/.omp, so
          # the container's omp started as a fresh install — its first-run
          # setup wizard, no provider signed in — while local mode, running
          # the host's omp against the real ${HOME}, picked up the sign-in
          # with no extra steps. omp keeps its state under ${HOME}/.omp/agent:
          # config.yml (settings, default model) and agent.db, the SQLite
          # store whose auth_credentials table holds every provider's OAuth
          # record or API key — there is no auth.json to stage as pi has.
          # bin/omp-backend.js copies an allowlist of that directory (never
          # the host's transcripts, ~360 MB of extracted natives, daemon
          # sockets or logs) into the staging dir and, like pi-backend.js
          # --stage, keeps only the selected provider's credential rows:
          # AGENT_MODEL=provider/model names it, otherwise config.yml's
          # modelRoles do. Same H6 boundary as every other backend: the
          # container writes to the throwaway copy, never to ${HOME}/.omp —
          # with ONE narrow, host-driven exception (#7922): an OAuth
          # credential is a single-use refresh token, so when omp in the
          # container refreshes it, the host's copy is revoked. The host
          # writes the refreshed row back into ${HOME}/.omp/agent/agent.db
          # (bin/omp-backend.js --sync-back: only the selected provider's
          # existing row, only its credential columns, only when strictly
          # newer) on a timer below and once more in cleanup_container.
          # Nothing else the container writes to the staged copy ever
          # reaches the host. --stage also refuses to start when the
          # selected provider's stored credential is already disabled,
          # naming omp's recorded cause and the fix (/login on the host),
          # instead of starting a container whose omp would silently fall
          # back to some other provider's model.
          if [ -d "${HOME}/.omp/agent" ]; then
            if ! node bin/omp-backend.js --stage "${HOME}/.omp" "${CLI_STAGE}/.omp" "${AGENT_MODEL:-}"; then
              echo "ERROR: could not stage ${HOME}/.omp for the container (see above)." >&2
              # The cleanup trap is not registered yet; do not leave a copy of
              # the credential store behind.
              rm -rf "${CLI_STAGE}"
              exit 1
            fi
            CLI_MOUNTS="-v ${CLI_STAGE}/.omp:/home/dev/.omp${VOLSUF}"
          else
            echo "⚠  ${HOME}/.omp/agent does not exist, so no omp sign-in can be staged into the container."
            echo ""
            echo "    omp will open its first-run setup wizard, and the relay will wait at it"
            echo "    until someone completes the provider sign-in in the container's pane —"
            echo "    and that sign-in is discarded with the container. To sign in once and"
            echo "    keep it, quit this, run omp on the host and complete its setup, then"
            echo "    re-run: just contribute-hive ${BACKEND}"
            echo ""
          fi
          # SECURITY (H6 / CWE-668) EXCEPTION, the same one pi has above, but
          # OPT-IN and ONLY when both hold: the operator set
          # HIVE_OMP_HOST_NETWORK=1 (environment or contributor.env), and a
          # model that does omp's work is served on this host: the primary
          # (AGENT_MODEL as provider/model, else config.yml's
          # modelRoles.default) or, when config.yml turns prewalk on, the
          # prewalk target omp hands the edits to (prewalk.into, default the
          # smol role) or a model a subagent runs on (task.agentModelOverrides). It is served on this host when it names a
          # local model provider (ollama, llama.cpp, lm-studio, vllm, ...) or
          # a models.yml provider whose baseUrl is loopback. A local model
          # without the opt-in stays on bridge networking and the launch says
          # how to opt in; hosted models ignore the flag, and the launch says
          # which model decided. Under bridge
          # networking "localhost" inside the container is the container
          # itself, so omp could not reach that server, printed "Default
          # model <x> not found. Using <y>" and worked the task on a hosted
          # model instead. What host networking exposes: the container shares
          # the host's network namespace, so every service on the host's
          # loopback is reachable (the model server's own unauthenticated API
          # included), as are host abstract UNIX sockets (X11, ICE); it can
          # bind and listen on every host interface, LAN-facing ones too, and
          # squat loopback ports; and its traffic leaves from the host's own
          # address, past bridge-level firewall rules. What stays protected:
          # ~/.omp is still the throwaway staged copy above (the container
          # never writes the host's real config), the staged credential
          # store and models.yml are still narrowed to the selected
          # providers, and the only thing that travels back is the #7922
          # sync-back of the selected provider's refreshed row. Hosted
          # working models keep bridge networking even with a local advisor,
          # and any failure of the query below also keeps bridge networking
          # (bin/omp-backend.js ompHostNetworkDecision has the rules). On
          # macOS, podman machine's host network is its Linux VM, not this
          # Mac, so it could not reach the server anyway: bridge networking
          # stays, as pi's MLX route refuses podman machine above.
          if OMP_LOCAL_MODEL="$(node bin/omp-backend.js --needs-host-network "${HOME}/.omp" "${AGENT_MODEL:-}" 2>/dev/null)"; then
            if [[ "$(uname -s)" == "Darwin" && "$RUNTIME" == "podman" ]]; then
              echo "omp: selected model ${OMP_LOCAL_MODEL}, but podman machine's host network is its Linux VM, not this Mac, so the container keeps bridge networking and omp will fall back to another model (Docker Desktop 4.34+ with host networking enabled can reach it)."
            elif [[ "${HIVE_OMP_HOST_NETWORK:-}" == "1" ]]; then
              NET_FLAGS="--network host"
              echo "omp: selected model ${OMP_LOCAL_MODEL}; HIVE_OMP_HOST_NETWORK=1, so the container uses host networking (as pi does) so it can reach it."
            else
              echo "omp: selected model ${OMP_LOCAL_MODEL}, but the container stays on bridge networking, so omp cannot reach it and will fall back to another model."
              echo "  To opt in, set HIVE_OMP_HOST_NETWORK=1 in contributor.env; what host networking exposes is listed in docs/backend-setup.md (the omp row)."
            fi
          elif [[ -n "${OMP_LOCAL_MODEL}" ]]; then
            echo "omp: ${OMP_LOCAL_MODEL}, so host networking was not granted and the container keeps bridge networking."
          fi
          ;;
        agy)
          # agy keeps its state under the host's agy home (the .gemini
          # directory). The contributor's real one is NEVER read or written by
          # this recipe (#23818): it belongs to the host's own Google sign-in
          # and OS keyring, and a container must not inherit or disturb either.
          #
          # Instead the container gets a fresh, ephemeral agy home, and an
          # opted-in, container-only credential store carries a sign-in minted
          # INSIDE a container across bounded runs (HIVE_AGY_PERSIST_AUTH=1).
          # The store is deliberately NOT under {{config_dir}}: that directory
          # is mounted read-write into the container at /home/dev/.config/hive,
          # which would make the store container-writable and defeat the
          # allowlisted sync-back. It lives in the XDG data directory instead
          # (not mounted), separated per named contributor instance.
          # The store is never seeded from the host: agy's OAuth refresh token
          # is single-use, so the host and a container copying the same token
          # would silently log each other out after the first refresh, the
          # failure #7922 and #22403 closed for omp and claude. Only the
          # credential agy wrote in a container, a separate grant, ever reaches
          # the store.
          #
          # Verified on #23818 in a container with no desktop keyring: an
          # interactive agy 1.5.x login writes
          # .gemini/antigravity-cli/antigravity-oauth-token (0600, about 584
          # bytes), and staging only that file into a clean home skips the
          # Google login and lets `agy models` and `agy -p` run unattended.
          # oauth_creds.json and google_accounts.json, named in the original
          # request, were not written by agy 1.5.x and are not staged.
          #
          # #23921: the host agy home is never read or staged here. A host
          # sign-in that lives in the OS keyring (agy logs "authenticated via
          # keyring", no credential file under ~/.gemini) could not transfer
          # anyway, and the host keyring is deliberately never mounted. The
          # supported container sign-in is the interactive one inside the
          # container; HIVE_AGY_PERSIST_AUTH=1 keeps it across bounded runs
          # through the container-only store below (#23818).
          # H6 (CWE-668) is intact: the container writes only the ephemeral,
          # cleanup_container-destroyed staging copy, and bin/agy-backend.js
          # syncs back exactly one allowlisted regular file, atomically at
          # 0600, into the host-owned store. The sync never follows a symlink,
          # is size-bounded, and only replaces a credential the store did not
          # install at least as recently (a host-recorded install time gates
          # it). It runs once, at exit, not on a timer while the container is
          # live.
          mkdir -p "${CLI_STAGE}/.gemini"
          chmod 700 "${CLI_STAGE}/.gemini"
          AGY_AUTH_STORE="${XDG_DATA_HOME:-${HOME}/.local/share}/hive"
          # AGY_PERSIST is the validated decision that both this staging and
          # cleanup_container read. The flag accepts the same spellings as the
          # other hive on/off switches (1|true|yes|on), not only the literal 1.
          # Validating the instance name here means an invalid value disables
          # persistence for the whole run instead of staging from one store and
          # saving to another.
          AGY_PERSIST=""
          case "$(printf '%s' "${HIVE_AGY_PERSIST_AUTH:-}" | LC_ALL=C tr 'A-Z' 'a-z')" in
            1|true|yes|on) AGY_PERSIST=1 ;;
          esac
          if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" && "${AGY_PERSIST}" == "1" ]]; then
            # The instance name becomes a path component. Match
            # hive_instance_name (bin/contributor-local-relay.sh): at most 64
            # characters, and "." and ".." refused, since a ".." would put the
            # store back at the shared default and two containers would race
            # one single-use refresh token.
            if [[ "${HIVE_CONTRIBUTOR_INSTANCE}" =~ ^[A-Za-z0-9._-]{1,64}$ \
                  && "${HIVE_CONTRIBUTOR_INSTANCE}" != "." \
                  && "${HIVE_CONTRIBUTOR_INSTANCE}" != ".." ]]; then
              AGY_AUTH_STORE="${AGY_AUTH_STORE}/instances/${HIVE_CONTRIBUTOR_INSTANCE}"
            else
              echo "⚠  HIVE_CONTRIBUTOR_INSTANCE must be 1-64 characters of letters, digits, '.', '_' or '-', and not '.' or '..'; not persisting the agy sign-in this run (#23818)." >&2
              AGY_PERSIST=""
            fi
          fi
          AGY_AUTH_STORE="${AGY_AUTH_STORE}/agy-auth"
          if [[ "${AGY_PERSIST}" == "1" ]]; then
            if command -v node >/dev/null 2>&1; then
              node bin/agy-backend.js --stage "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini" \
                || echo "⚠  could not stage the container-only agy credential store; agy starts signed out this run (#23818)." >&2
            else
              echo "⚠  HIVE_AGY_PERSIST_AUTH=1 needs node on the host to stage the container-only agy credential; agy starts signed out this run. Install node or unset HIVE_AGY_PERSIST_AUTH (#23818)." >&2
              AGY_PERSIST=""
            fi
          fi
          CLI_MOUNTS="-v ${CLI_STAGE}/.gemini:/home/dev/.gemini${VOLSUF}"
          ;;
        opencode)
          # opencode auth login writes a credential file (not an interactive
          # per-session OAuth flow like agy), so it CAN inherit a signed-in
          # session via a mount — stage it if present.
          if [ -d "${HOME}/.local/share/opencode" ]; then
            stage_copy "${HOME}/.local/share/opencode" "opencode"
            CLI_MOUNTS="-v ${CLI_STAGE}/opencode:/home/dev/.local/share/opencode${VOLSUF}"
          fi
          ;;
        openhands)
          # OpenHands keeps provider credentials in agent_settings.json under
          # OPENHANDS_PERSISTENCE_DIR (default ~/.openhands). Stage ONLY that
          # file, never the directory: ~/.openhands also holds conversations/,
          # a full JSON transcript of every session the contributor has run
          # on this machine (src/crux/agent/repeat_failure_openhands.go
          # parses it) — the same transcript exposure #7836 closed for
          # ~/.claude (#27282). LLM_* env vars are forwarded separately below.
          OPENHANDS_DIR="${OPENHANDS_PERSISTENCE_DIR:-${HOME}/.openhands}"
          if [ -f "${OPENHANDS_DIR}/agent_settings.json" ]; then
            mkdir -p "${CLI_STAGE}/.openhands"
            if cp -p "${OPENHANDS_DIR}/agent_settings.json" "${CLI_STAGE}/.openhands/agent_settings.json" 2>/dev/null; then
              echo "Staged:    agent_settings.json from ${OPENHANDS_DIR} (allowlist: agent_settings.json; conversations/ stays on the host)"
            else
              # A failed copy must not be silent (#27285 review): the launch
              # still mounts the (empty) staged directory, so say so rather
              # than let the contributor discover an unauthenticated run.
              echo "Staged:    nothing from ${OPENHANDS_DIR} (agent_settings.json could not be copied: the container starts without the saved setup)"
            fi
            CLI_MOUNTS="-v ${CLI_STAGE}/.openhands:/home/dev/.openhands${VOLSUF}"
          fi
          ;;
        omnigent)
          # Stage ONLY Omnigent's credential files, never the directory.
          # ~/.omnigent also holds omnigent.db (every prior session and turn),
          # logs/ (full JSON conversation dumps) and debug/ (SSE event tapes)
          # — the same transcript-exposure problem #7836 closed for ~/.claude.
          #   auth_tokens.json — persisted server session tokens
          #   config.yaml      — provider/LLM configuration. Its `server:`
          #                      default is NOT honoured: the launch line pins
          #                      `--server local` (backends.conf) so a remote
          #                      server from `omnigent login <url>` can never
          #                      take the session out of this container.
          mkdir -p "${CLI_STAGE}/.omnigent"
          if [ -d "${HOME}/.omnigent" ]; then
            staged=""
            for f in auth_tokens.json config.yaml; do
              if [ -f "${HOME}/.omnigent/${f}" ] && cp -p "${HOME}/.omnigent/${f}" "${CLI_STAGE}/.omnigent/${f}" 2>/dev/null; then
                staged="${staged:+${staged} }${f}"
              fi
            done
            echo "Staged:    ${staged:-nothing} from ${HOME}/.omnigent (allowlist: auth_tokens.json config.yaml; omnigent.db, logs/ and debug/ stay on the host)"
          fi
          CLI_MOUNTS="-v ${CLI_STAGE}/.omnigent:/home/dev/.omnigent${VOLSUF}"
          # ~/.databrickscfg is the one credential file outside ~/.omnigent that
          # detect_cli (bin/contributor-agent.sh) accepts; stage that single
          # file so the container's verdict matches the host preflight.
          if [ -s "${HOME}/.databrickscfg" ] && cp -p "${HOME}/.databrickscfg" "${CLI_STAGE}/.databrickscfg" 2>/dev/null; then
            echo "Staged:    .databrickscfg from ${HOME}"
            CLI_MOUNTS="${CLI_MOUNTS} -v ${CLI_STAGE}/.databrickscfg:/home/dev/.databrickscfg${VOLSUF}"
          fi
          ;;
      esac
      if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" ]]; then
        CONTAINER_NAME="hive-contributor-${HIVE_CONTRIBUTOR_INSTANCE}"
      else
        CONTAINER_NAME="hive-contributor-${BACKEND}-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' ')"
      fi
      # Pi receives ONLY the selected provider's official credential variables.
      # A contributor may have keys for several providers in their shell; handing
      # all of them to an unconfined agent would violate least privilege and make
      # provider selection observable through unrelated secrets (#5039).
      PROVIDER_ENV_ARGS=()
      add_provider_env() {
        local name="$1"
        # Docker/Podman resolve a name-only --env from this process. The secret
        # value therefore never appears in the runtime command's argv.
        if [[ -n "${!name:-}" ]]; then PROVIDER_ENV_ARGS+=("-e" "${name}"); fi
      }
      if [[ "$BACKEND" == "pi" ]]; then
        while IFS= read -r name; do
          if [[ -n "$name" ]]; then add_provider_env "$name"; fi
        done < <(node bin/pi-backend.js --env-names "${AGENT_MODEL}")
      elif [[ "$BACKEND" == "cline" ]]; then
        # Authentication comes only from the narrowed provider file.
        :
      else
        for name in ANTHROPIC_API_KEY OPENROUTER_API_KEY OPENAI_API_KEY OPENAI_HOST OPENAI_BASE_PATH GOOGLE_API_KEY GEMINI_API_KEY OLLAMA_API_KEY DATABRICKS_TOKEN OMNIGENT_API_KEY GOOSE_API_KEY GOOSE_PROVIDER GOOSE_MODEL KIRO_API_KEY BOB_API_KEY BOBSHELL_API_KEY HIVE_LITELLM_ENDPOINT HIVE_LITELLM_API_KEY KILO_AUTH_CONTENT KILO_CONFIG_CONTENT KILO_API_KEY KILO_ORG_ID META_API_KEY LLM_API_KEY LLM_BASE_URL LLM_MODEL; do
          add_provider_env "$name"
        done
        # For a server that takes a bearer token only (vLLM --api-key). Not for
        # claude: there it would replace the contributor's own sign-in.
        if [[ "$BACKEND" == "litellm" ]]; then add_provider_env ANTHROPIC_AUTH_TOKEN; fi
        # The Copilot sign-in a review sandbox keeps (#28687); copilot only.
        if [[ "$BACKEND" == "copilot" ]]; then add_provider_env COPILOT_GITHUB_TOKEN; fi
      fi
      # contributor.env has already been sourced with export enabled, so
      # projected reserves take precedence and absent keys keep shell values.
      # Local model server (#25051 H19): reach a model server on this machine
      # through the runtime's host alias, never host networking. The launcher
      # re-checks the saved URL (a public host is refused) and rewrites a
      # loopback host to the alias; on a Linux host, where the alias reaches
      # the container network's gateway and not the host's loopback, a small
      # gateway forwarder bridges that last hop (#25178). The key travels by
      # name so its value stays out of the runtime argv.
      MODEL_SERVER_ARGS=()
      MODEL_SERVER_FORWARDER_PID=""
      MODEL_SERVER_FORWARDER_OUT=""
      if [[ -n "${HIVE_LOCAL_MODEL_URL:-}" ]]; then
        case "$BACKEND" in
          claude|codex|opencode) ;;
          *) echo "ERROR: ${BACKEND} has no base-URL route for a local model server; use claude, codex or opencode, or remove it with: hivectl hives relay edit <name> --model-server \"\"" >&2; exit 1 ;;
        esac
        MODEL_SERVER_ALIAS="host.docker.internal"
        [[ "$RUNTIME" == "podman" ]] && MODEL_SERVER_ALIAS="host.containers.internal"
        # Linux loopback forwarder (#25178): on a Linux host the alias lands
        # on the container network's gateway address, which a model server
        # bound only to loopback does not answer. When the plan says so, a
        # small forwarder owned by this launch listens on the gateway address
        # (never 0.0.0.0, never a public interface) on a random port and
        # copies the bytes of every connection that presents the model server
        # key to the loopback endpoint; cleanup_container stops it
        # with the container, and its parent-death watch covers a launcher
        # killed without a cleanup. Where the runtime translates the alias
        # itself (Docker Desktop, rootless runtimes, podman machine) or the
        # server already listens on the gateway, the plan says no and the
        # alias endpoint stands.
        MODEL_SERVER_FORWARD_PORT=""
        # plan_field reads one KEY=VALUE line out of the forwarder plan's
        # output; the plan prints each key at most once.
        plan_field() { printf '%s\n' "${MODEL_SERVER_PLAN}" | sed -n "s/^$1=//p"; }
        if [[ "$(uname -s)" == "Linux" ]]; then
          if ! MODEL_SERVER_PLAN="$(node "{{justfile_directory()}}/bin/lib/local-model-forwarder.js" --plan "${HIVE_LOCAL_MODEL_URL}" "${RUNTIME}")"; then
            exit 1
          fi
          if [[ "$(plan_field forward)" == "yes" ]]; then
            # The forwarder authenticates every connection with the relay's
            # model server key (it answers 401 to a first request without it
            # and never dials the server for it): the gateway is reachable
            # from other containers and LAN peers. No key, no forwarder: fail
            # closed instead of exposing a loopback-only server (#25634). The
            # key reaches the forwarder through its environment, never argv.
            # Keep this message in step with relayModelForwarderNoKeyError in
            # src/pkg/hivectl/relay_model_forwarder.go (hivectl's launcher).
            if [[ -z "${HIVE_LOCAL_MODEL_KEY_ENV:-}" || -z "${!HIVE_LOCAL_MODEL_KEY_ENV:-}" ]]; then
              echo "ERROR: the local model server listens on loopback only, and reaching it from the container needs the gateway forwarder," >&2
              echo "  which would expose it on the container network's gateway (reachable from other containers and LAN peers)." >&2
              echo "  The forwarder requires the model server key on every connection: name it with" >&2
              echo "  hivectl hives relay edit <name> --model-server-key-env <VAR> (and export VAR)," >&2
              echo "  or bind the model server to an address the container can reach." >&2
              exit 1
            fi
            MODEL_SERVER_PLAN_BIND="$(plan_field bind)"
            MODEL_SERVER_PLAN_TARGET_HOST="$(plan_field target_host)"
            MODEL_SERVER_PLAN_TARGET_PORT="$(plan_field target_port)"
            MODEL_SERVER_FORWARDER_OUT="$(mktemp "${TMPDIR:-/tmp}/hive-model-forwarder.XXXXXX")"
            HIVE_LOCAL_MODEL_KEY="${!HIVE_LOCAL_MODEL_KEY_ENV}" \
              node "{{justfile_directory()}}/bin/lib/local-model-forwarder.js" --serve \
              --bind "${MODEL_SERVER_PLAN_BIND}" --target-host "${MODEL_SERVER_PLAN_TARGET_HOST}" \
              --target-port "${MODEL_SERVER_PLAN_TARGET_PORT}" >"${MODEL_SERVER_FORWARDER_OUT}" 2>&1 &
            MODEL_SERVER_FORWARDER_PID=$!
            # Wait (bounded) for the forwarder's port line; one that cannot
            # bind exits on its own, so its output names the failure.
            for _ in $(seq 1 100); do
              MODEL_SERVER_FORWARD_PORT="$(sed -n 's/^port=//p' "${MODEL_SERVER_FORWARDER_OUT}" | head -n1)"
              [[ -n "${MODEL_SERVER_FORWARD_PORT}" ]] && break
              kill -0 "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || break
              sleep 0.1
            done
            if [[ -z "${MODEL_SERVER_FORWARD_PORT}" ]]; then
              # Kill BEFORE waiting: a forwarder still alive but silent past
              # the poll budget would otherwise be waited on forever — the
              # poll above is bounded, this wait must be too.
              kill "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
              wait "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
              echo "ERROR: the local model gateway forwarder did not start:" >&2
              cat "${MODEL_SERVER_FORWARDER_OUT}" >&2
              rm -f "${MODEL_SERVER_FORWARDER_OUT}"
              MODEL_SERVER_FORWARDER_OUT=""
              exit 1
            fi
          fi
        fi
        # The forwarder port argument is deliberately UNQUOTED: a quoted empty
        # third argument would fail local-model-endpoint.js's port check on
        # every launch without a forwarder; the value is numeric or absent.
        if ! MODEL_SERVER_ENDPOINT="$(node "{{justfile_directory()}}/bin/lib/local-model-endpoint.js" "${HIVE_LOCAL_MODEL_URL}" "${MODEL_SERVER_ALIAS}" ${MODEL_SERVER_FORWARD_PORT:-})"; then
          if [[ -n "${MODEL_SERVER_FORWARDER_PID}" ]]; then
            kill "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
            wait "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
            rm -f "${MODEL_SERVER_FORWARDER_OUT}"
          fi
          exit 1
        fi
        MODEL_SERVER_ARGS+=(-e "HIVE_LOCAL_MODEL_ENDPOINT=${MODEL_SERVER_ENDPOINT}")
        if [[ "$RUNTIME" != "podman" ]]; then
          # Podman defines host.containers.internal itself; Docker on Linux needs the mapping.
          MODEL_SERVER_ARGS+=(--add-host "${MODEL_SERVER_ALIAS}:host-gateway")
        fi
        if [[ -n "${HIVE_LOCAL_MODEL_KEY_ENV:-}" && -n "${!HIVE_LOCAL_MODEL_KEY_ENV:-}" ]]; then
          export HIVE_LOCAL_MODEL_KEY="${!HIVE_LOCAL_MODEL_KEY_ENV}"
          MODEL_SERVER_ARGS+=(-e HIVE_LOCAL_MODEL_KEY)
        fi
        if [[ -n "${MODEL_SERVER_FORWARD_PORT}" ]]; then
          echo "Local model server: ${MODEL_SERVER_ENDPOINT} (from the container, via the gateway forwarder ${MODEL_SERVER_PLAN_BIND}:${MODEL_SERVER_FORWARD_PORT} -> ${MODEL_SERVER_PLAN_TARGET_HOST}:${MODEL_SERVER_PLAN_TARGET_PORT})"
        else
          echo "Local model server: ${MODEL_SERVER_ENDPOINT} (from the container)"
        fi
      fi
      QUOTA_RESERVE_ARGS=()
      for quota_var in HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT \
        HIVE_CONTRIBUTOR_QUOTA_{SHORT,WEEKLY,SIMPLE,MEDIUM,COMPLEX,UNKNOWN}_MIN_REMAINING_PCT; do
        if [[ -n "${!quota_var:-}" ]]; then
          QUOTA_RESERVE_ARGS+=(-e "$quota_var=${!quota_var}")
        fi
      done
      # Quota-guard command path (#6953). `just contribute-quota …` on the host
      # writes overrides into HIVE_CONTRIBUTOR_QUOTA_POOL_DIR and the relay reads
      # them there, so the container needs the host directory itself, not just
      # its name: mount it and point the relay (and the in-container quota
      # publisher) at the mount. Podman gets the shared `z` label, not the
      # private `Z` of the other mounts, because the pool is meant to be shared
      # by every relay on the account and a second container's `Z` relabel would
      # lock the first one out. krun goes through podman, so it gets the same
      # mount. The account is part of the pool key, so it travels too, by name
      # only so the value stays out of the runtime argv.
      QUOTA_POOL_ARGS=()
      INSTANCE_STATE_ARGS=()
      if [[ "${HIVE_RELAY_IMAGE_UPDATE_RESTART:-}" == "1" ]]; then
        INSTANCE_STATE_ARGS+=(-e HIVE_RELAY_IMAGE_UPDATE_RESTART=1)
      fi
      if [[ -n "${HIVE_CONTRIBUTOR_INSTANCE:-}" ]]; then
        INSTANCE_STATE_ARGS+=(
          -e HIVE_CONTRIBUTOR_CONFIG_DIR=/home/dev/.config/hive
          -e HIVE_RELAY_PID_FILE=/home/dev/.config/hive/contributor-relay.pid
          -e HIVE_HUBS_SEEN_FILE=/home/dev/.config/hive/hubs-seen.json
          -e HIVE_RELAY_STATUS_FILE=/home/dev/.config/hive/relay-status.json
          -e HIVE_RELAY_ACTIVITY_FILE=/home/dev/.config/hive/relay-activity.jsonl
          -e HIVE_RELAY_AUDIT_DIR=/home/dev/.config/hive/relay-audit
          -e HIVE_MCP_CONFIG_FILE=/home/dev/.config/hive/mcp.json
          -e HIVE_TASK_FILE=/home/dev/.config/hive/contributor-task.json
          -e HIVE_GH_TOKEN_CACHE=/home/dev/.config/hive/contributor-gh-token.cache
        )
      fi
      if [[ -n "${HIVE_CONTRIBUTOR_QUOTA_POOL_DIR:-}" ]]; then
        QUOTA_POOL_CTR_DIR="/home/dev/.hive-quota-pool"
        mkdir -p -- "${HIVE_CONTRIBUTOR_QUOTA_POOL_DIR}"
        # Absolute, or docker would take it for a named volume.
        QUOTA_POOL_HOST_DIR="$(cd -- "${HIVE_CONTRIBUTOR_QUOTA_POOL_DIR}" && pwd -P)"
        QUOTA_POOL_SUF=""
        if [[ "$RUNTIME" == "podman" ]]; then QUOTA_POOL_SUF=":z"; fi
        QUOTA_POOL_ARGS+=(
          -v "${QUOTA_POOL_HOST_DIR}:${QUOTA_POOL_CTR_DIR}${QUOTA_POOL_SUF}"
          -e "HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=${QUOTA_POOL_CTR_DIR}"
        )
        if [[ -n "${HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT:-}" ]]; then
          export HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT
          QUOTA_POOL_ARGS+=(-e HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT)
        fi
      fi
      # NOTE: deliberately NOT --rm. With --rm the runtime deletes the
      # container the instant it exits, taking its logs with it — so a
      # container that dies during startup leaves nothing to diagnose
      # (the user just sees "no such container"). We remove it ourselves
      # in the cleanup trap below, after the logs have been read.
      OMP_SYNC_PID=""
      CLAUDE_RESTAGE_PID=""
      # #26601: both are set here, not only in the opt-in auto-update block
      # below, because the recipe runs under `set -u` and each has a reader
      # on a path a launch with auto-update off still takes: the cleanup
      # trap reads IMAGE_UPDATE_PID on every exit, and the post-stop restart
      # check below reads IMAGE_UPDATE_MARKER. An unassigned
      # IMAGE_UPDATE_PID made every launch (auto-update off) fail in the
      # cleanup trap.
      IMAGE_UPDATE_MARKER=""
      IMAGE_UPDATE_PID=""
      cleanup_container() {
        "$RUNTIME" rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
        # #25178: the Linux loopback gateway forwarder lives exactly as long
        # as the relay's container; stop it before the launch ends.
        if [ -n "${MODEL_SERVER_FORWARDER_PID:-}" ]; then
          kill "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
          wait "${MODEL_SERVER_FORWARDER_PID}" 2>/dev/null || true
        fi
        rm -f "${MODEL_SERVER_FORWARDER_OUT:-}" 2>/dev/null || true
        # #22412: stop re-staging the Claude login before the staging dir goes.
        if [ -n "${CLAUDE_RESTAGE_PID}" ]; then
          kill "${CLAUDE_RESTAGE_PID}" 2>/dev/null || true
          wait "${CLAUDE_RESTAGE_PID}" 2>/dev/null || true
        fi
        # #26601: stop the image auto-update watcher with the container.
        if [ -n "${IMAGE_UPDATE_PID}" ]; then
          kill "${IMAGE_UPDATE_PID}" 2>/dev/null || true
          wait "${IMAGE_UPDATE_PID}" 2>/dev/null || true
        fi
        # #7922: omp's OAuth refresh tokens are single-use. When the container
        # refreshed the staged copy, the host's row became a revoked token and
        # the host's own omp (and every later launch, which stages that dead
        # row) broke. Write the container's newer credential row back before
        # the copy is destroyed. Narrow by construction: only the selected
        # provider's existing row, only its credential columns, only when
        # strictly newer — never config.yml or anything else the container
        # wrote (see syncBackOmp in bin/omp-backend.js). Stop the timer-driven
        # pass (started below) first, so the two never run over the same row
        # at once; a pass already mid-write is harmless — the UPDATE is
        # guarded on updated_at, so the second writer finds nothing to do.
        if [ -n "${OMP_SYNC_PID}" ]; then
          kill "${OMP_SYNC_PID}" 2>/dev/null || true
          wait "${OMP_SYNC_PID}" 2>/dev/null || true
        fi
        if [ "${BACKEND}" = "omp" ] && [ -n "${CLI_STAGE:-}" ] && [ -f "${CLI_STAGE}/.omp/agent/agent.db" ]; then
          node bin/omp-backend.js --sync-back "${HOME}/.omp" "${CLI_STAGE}/.omp" "${AGENT_MODEL:-}" \
            || echo "⚠  could not write the container's refreshed omp sign-in back to ${HOME}/.omp; if omp on the host now fails to refresh, run omp and /login again (#7922)." >&2
        fi
        # A Ctrl-C in the launcher interrupts `logs -f`/`wait` before the
        # recipe sets FINAL_EXIT, so the EXIT trap would otherwise find it
        # unset and skip the agy save below. The INT/TERM handler stops the
        # container first; read the container's own exit code here so a clean
        # stop (entrypoint cleanup exits 0) still counts as a clean exit.
        if [ -z "${FINAL_EXIT:-}" ] && [ -n "${CONTAINER_NAME:-}" ]; then
          FINAL_EXIT=$("$RUNTIME" inspect -f '{{ "{{" }}.State.ExitCode{{ "}}" }}' "${CONTAINER_NAME}" 2>/dev/null || echo "unknown")
        fi
        # #23818: agy's OAuth refresh token is single-use too. Save the
        # credential an interactive login minted in the container before the
        # throwaway copy is destroyed, so the next bounded run starts signed
        # in. This is the only sync-back: it runs here, after the container has
        # exited cleanly (exit code 0), never on a timer while the container is
        # live and never from a failed run. Narrow by construction: one
        # allowlisted regular file, atomic 0600 install, no symlink following,
        # and a host-recorded install time gates rollback (see
        # syncBackAgyAuth in bin/agy-backend.js).
        if [ "${BACKEND}" = "agy" ] && [ "${AGY_PERSIST:-}" = "1" ] \
           && [ "${FINAL_EXIT:-}" = "0" ] \
           && [ -n "${AGY_AUTH_STORE:-}" ] && [ -d "${CLI_STAGE:-}/.gemini" ]; then
          # Rootless Docker (below) leaves the container-written file owned by
          # an unmapped sub-uid, which the host user cannot read. Hand the
          # staged tree back to the host user before reading it; the later
          # chown-back is then a no-op. Podman uses keep-id, so it is Docker
          # only.
          if [ -n "${DOCKER_ROOTLESS}" ]; then
            rootless_stage_owner 0:0 "${CLI_STAGE}/.gemini" >/dev/null 2>&1 || true
          fi
          if command -v node >/dev/null 2>&1; then
            node bin/agy-backend.js --sync-back "${AGY_AUTH_STORE}" "${CLI_STAGE}/.gemini" \
              || echo "⚠  could not save the container's agy sign-in to ${AGY_AUTH_STORE}; a later bounded run may need a new Google sign-in (#23818)." >&2
          fi
        fi
        # Remove the ephemeral CLI config staging dir (H6). Any config the
        # container wrote — including a malicious injection — dies with it and
        # never touches the contributor's real host config.
        # Rootless Docker: hand the staged trees back to the host user first,
        # otherwise the sub-uid-owned files cannot be removed from the host.
        if [ -n "${DOCKER_ROOTLESS}" ] && [ "${#ROOTLESS_STAGES[@]}" -gt 0 ]; then
          rootless_stage_owner 0:0 "${ROOTLESS_STAGES[@]}" >/dev/null 2>&1 || true
        fi
        [ -n "${CLI_STAGE:-}" ] && rm -rf "${CLI_STAGE}" 2>/dev/null || true
        [ -n "${ENV_STAGE:-}" ] && rm -rf "${ENV_STAGE}" 2>/dev/null || true
        [ -n "${CONFIG_STAGE:-}" ] && rm -rf "${CONFIG_STAGE}" 2>/dev/null || true
        [ -n "${GH_STAGE:-}" ] && rm -rf "${GH_STAGE}" 2>/dev/null || true
      }
      # rootless_stage_owner <uid:gid> <dir>...: chown bind-mount sources from
      # inside the daemon's user namespace (container root == host user), so
      # uid 1000 in the container owns them while modes stay exactly as copied
      # (0600 stays 0600). 0:0 maps ownership back to the host user.
      rootless_stage_owner() {
        local owner="$1" d i=0 vols=() paths=()
        shift
        for d in "$@"; do
          vols+=(-v "${d}:/stage/${i}")
          paths+=("/stage/${i}")
          i=$((i + 1))
        done
        "$RUNTIME" run --rm --user 0:0 --entrypoint chown "${vols[@]}" {{hive_image}} -R "$owner" "${paths[@]}"
      }
      # Ctrl-C in the launcher (or on the krun "Ctrl-C here stops" prompt)
      # normally interrupts `logs -f`/`wait` before FINAL_EXIT is set, and the
      # EXIT trap then sees an unset value and skips the agy save. Stop the
      # container cleanly instead (its entrypoint cleanup exits 0); the EXIT
      # trap's inspect then reads that 0 and the sign-in is still saved.
      stop_container_on_signal() {
        if [ -n "${CONTAINER_NAME:-}" ]; then
          "$RUNTIME" stop "${CONTAINER_NAME}" >/dev/null 2>&1 || true
        fi
        exit 130
      }
      trap stop_container_on_signal INT TERM
      trap cleanup_container EXIT
      report_container_termination() {
        local exit_code="$1" oom_killed
        oom_killed=$("$RUNTIME" inspect -f '{{ "{{" }}.State.OOMKilled{{ "}}" }}' "${CONTAINER_NAME}" 2>/dev/null || echo "unknown")
        if [[ "$oom_killed" == "true" ]]; then
          echo "  Cause:     the container was OOM-killed after exceeding available memory."
          if [[ "$KRUN_MODE" == "true" ]]; then
            echo "             Under krun this is the microVM's VM memory: the guest (${KRUN_RAM_MIB:-krun default 1024} MiB)"
            echo "             plus the VMM outgrew the container limit."
          fi
          if [[ "$CONTAINER_MEMORY" == "none" || "$CONTAINER_MEMORY" == "0" ]]; then
            echo "  Memory:    unlimited by Hive (set HIVE_CONTAINER_MEMORY, for example 4g)"
          else
            echo "  Memory:    ${CONTAINER_MEMORY} (raise with HIVE_CONTAINER_MEMORY, for example 6g)"
          fi
        elif [[ "$exit_code" == "137" && "$KRUN_MODE" == "true" ]]; then
          # Stop signals do not reach a krun guest (crun#2158), so every stop
          # ends in SIGKILL: report it as a stop, not as memory pressure.
          echo "  Cause:     stopped (exit 137). Under krun a stop ends in SIGKILL because the stop"
          echo "             signal does not reach the guest; podman did not report an out-of-memory kill."
        elif [[ "$exit_code" == "137" ]]; then
          echo "  Cause:     SIGKILL (exit 137); the runtime did not mark an in-container OOM."
          echo "             Check the host's OOM logs for system-wide memory pressure."
        fi
      }
      # #24539: a GitHub sign-in stored by `hivectl contribute github-sign-in`
      # replaces the host's ~/.config/gh as the container's gh config, so a
      # machine without gh can run a relay. Like the env files, it is staged:
      # the copy is mounted read-only as ~/.config/gh AND over the original's
      # path inside the read-write config mount, so the container can never
      # rewrite the credential hivectl reads on the host. The cleanup trap
      # removes GH_STAGE.
      if [[ -f "{{config_dir}}/gh/hosts.yml" ]]; then
        GH_STAGE="$(mktemp -d "${TMPDIR:-/tmp}/hive-gh-stage.XXXXXX")"
        chmod 700 "${GH_STAGE}"
        cp -p "{{config_dir}}/gh/hosts.yml" "${GH_STAGE}/hosts.yml"
        chmod 600 "${GH_STAGE}/hosts.yml"
        GH_MOUNT_SRC="${GH_STAGE}"
        GH_SIGNIN_MOUNT_ARGS=(-v "${GH_STAGE}:/home/dev/.config/hive/gh${ROSUF}")
      fi
      if [[ -n "$DOCKER_ROOTLESS" ]]; then
        CONFIG_STAGE="$(mktemp -d "${TMPDIR:-/tmp}/hive-config-stage.XXXXXX")"
        chmod 700 "${CONFIG_STAGE}"
        cp -a "{{config_dir}}/." "${CONFIG_STAGE}/"
        CONFIG_MOUNT_SRC="${CONFIG_STAGE}"
        ROOTLESS_STAGES+=("${CONFIG_STAGE}")
        if [[ -n "${GH_STAGE}" ]]; then
          ROOTLESS_STAGES+=("${GH_STAGE}")
        elif [[ -d "${HOME}/.config/gh" ]]; then
          GH_STAGE="$(mktemp -d "${TMPDIR:-/tmp}/hive-gh-stage.XXXXXX")"
          chmod 700 "${GH_STAGE}"
          cp -a "${HOME}/.config/gh/." "${GH_STAGE}/"
          GH_MOUNT_SRC="${GH_STAGE}"
          ROOTLESS_STAGES+=("${GH_STAGE}")
        fi
        ROOTLESS_STAGES+=("${CLI_STAGE}")
        ROOTLESS_STAGES+=("${ENV_STAGE}")
        echo "Rootless Docker detected: staging config for the container user (modes unchanged)."
        if ! rootless_stage_owner 1000:1000 "${ROOTLESS_STAGES[@]}"; then
          echo "ERROR: could not prepare config for rootless Docker; use HIVE_CONTAINER_RUNTIME=podman." >&2
          exit 1
        fi
      fi
      # Give the container the host's time zone, so clocks the agent CLIs
      # print match the host's (hivecommons/hive#25504).
      HOST_TZ="${TZ:-}"
      if [[ -z "$HOST_TZ" && -L /etc/localtime ]]; then
        HOST_TZ="$(readlink -f /etc/localtime 2>/dev/null || true)"
        HOST_TZ="${HOST_TZ#*/zoneinfo/}"
      fi
      HOST_TZ="${HOST_TZ#:}"
      case "$HOST_TZ" in
        ""|/*|*..*|*[!A-Za-z0-9_+/-]*) HOST_TZ="" ;;
      esac
      "$RUNTIME" run -d \
        --name "${CONTAINER_NAME}" \
        ${RUNTIME_FLAGS} \
        "${RESOURCE_FLAGS[@]}" \
        ${NET_FLAGS} \
        -v "${CONFIG_MOUNT_SRC}:/home/dev/.config/hive${VOLSUF}" \
        -v "${ENV_STAGE}/contributor.env:/home/dev/.config/hive/contributor.env${VOLSUF}" \
        -v "${ENV_STAGE}/gh-auth.env:/home/dev/.config/hive/gh-auth.env${VOLSUF}" \
        ${CLI_MOUNTS} \
        "${CLI_ENV_ARGS[@]}" \
        -v "${GH_MOUNT_SRC}:/home/dev/.config/gh${ROSUF}" \
        "${GH_SIGNIN_MOUNT_ARGS[@]}" \
        -e HIVE_HUB="${HIVE_HUB:-{{hive_hub}}}" \
        -e AGENT_BACKEND="${BACKEND}" \
        -e GH_TOKEN="${GH_TOKEN:-}" \
        -e HIVE_USE_CONTRIBUTOR_GH=true \
        -e HIVE_CONTAINER_NAME="${CONTAINER_NAME}" \
        -e HIVE_CONTAINER_RUNTIME="${RUNTIME}" \
        ${HOST_TZ:+-e TZ="${HOST_TZ}"} \
        "${KRUN_ENV_ARGS[@]}" \
        -e HIVE_CONTRIBUTOR_ENV="/home/dev/.config/hive/contributor.env" \
        "${INSTANCE_STATE_ARGS[@]}" \
        "${PROVIDER_ENV_ARGS[@]}" \
        ${AGENT_MODEL:+-e AGENT_MODEL="${AGENT_MODEL}"} \
        ${AGENT_REASONING_EFFORT:+-e AGENT_REASONING_EFFORT="${AGENT_REASONING_EFFORT}"} \
        ${HIVE_AGENT_ROLE:+-e HIVE_AGENT_ROLE="${HIVE_AGENT_ROLE}"} \
        ${HIVE_CONTRIBUTOR_QUOTA_GUARD:+-e HIVE_CONTRIBUTOR_QUOTA_GUARD="${HIVE_CONTRIBUTOR_QUOTA_GUARD}"} \
        ${HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED:+-e HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED="${HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED}"} \
        ${HIVE_CONTRIBUTOR_BUDGET_KIND:+-e HIVE_CONTRIBUTOR_BUDGET_KIND="${HIVE_CONTRIBUTOR_BUDGET_KIND}"} \
        ${HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD:+-e HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD="${HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD}"} \
        "${QUOTA_RESERVE_ARGS[@]}" \
        "${MODEL_SERVER_ARGS[@]}" \
        "${QUOTA_POOL_ARGS[@]}" \
        ${CONTRIBUTOR_MODE:+-e CONTRIBUTOR_MODE="${CONTRIBUTOR_MODE}"} \
        ${HIVE_CODEX_AUTO_USE_BANKED_RESET:+-e HIVE_CODEX_AUTO_USE_BANKED_RESET="${HIVE_CODEX_AUTO_USE_BANKED_RESET}"} \
        ${HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE:+-e HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE="${HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE}"} \
        ${HIVE_SESSION+-e HIVE_SESSION="${HIVE_SESSION}"} \
        ${HIVE_MAX_NEW_TASKS:+-e HIVE_MAX_NEW_TASKS="${HIVE_MAX_NEW_TASKS}"} \
        ${HIVE_FIX_ONLY:+-e HIVE_FIX_ONLY="${HIVE_FIX_ONLY}"} \
        ${HIVE_AGENT_STRIP_AI_COAUTHORS:+-e HIVE_AGENT_STRIP_AI_COAUTHORS="${HIVE_AGENT_STRIP_AI_COAUTHORS}"} \
        ${HIVE_BATCH_IDLE_TIMEOUT:+-e HIVE_BATCH_IDLE_TIMEOUT="${HIVE_BATCH_IDLE_TIMEOUT}"} \
        ${HIVE_BATCH_POLL_INTERVAL:+-e HIVE_BATCH_POLL_INTERVAL="${HIVE_BATCH_POLL_INTERVAL}"} \
        {{hive_image}} > /dev/null
      # ^ HIVE_SESSION uses ${VAR+...} (no colon) on purpose: an explicit
      #   empty string is the relay's opt-out of session labeling and must be
      #   forwarded, while an unset variable must stay unset so the relay
      #   defaults the session to the backend name (kubestellar/hive#5605).
      # ^ HIVE_AGENT_ROLE (the spoke-agent lane the relay asks for) must be
      #   forwarded here: contributor-agent.sh sources contributor.env without
      #   exporting it, so neither a shell export nor a contributor.env line
      #   would otherwise reach the relay. The hub still checks the role.
      # ^ HIVE_CONTRIBUTOR_QUOTA_GUARD, HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED and
      #   HIVE_CONTRIBUTOR_BUDGET_{KIND,MONTHLY_CAP_USD} are forwarded for the
      #   same reason: the guard banner tells the operator to set them at launch.
      # ^ HIVE_MAX_NEW_TASKS / HIVE_FIX_ONLY / HIVE_BATCH_* bound one run to a
      #   batch of new tasks plus their fix-pr rework (hivecommons/hive#22785);
      #   they are launch-time options, forwarded for the same reason.

      {
      echo "Container: ${CONTAINER_NAME}"
      echo "Limits:    ${CONTAINER_MEMORY} memory, ${CONTAINER_CPUS} CPUs"
      if [[ "$KRUN_MODE" == "true" ]]; then
        if [[ -n "$KRUN_RAM_MIB" ]]; then
          KRUN_MEM_DESC="${KRUN_RAM_MIB} MiB guest of a ${CONTAINER_MEMORY} container limit"
        else
          KRUN_MEM_DESC="krun's 1 GiB default (no container memory limit)"
        fi
        if [[ -n "$KRUN_CPUS" ]]; then
          KRUN_CPU_DESC="${KRUN_CPUS} vCPUs"
        else
          KRUN_CPU_DESC="vCPUs follow the host's CPU count (at most 16)"
        fi
        echo "Isolation: microVM (krun), guest kernel ${KRUN_GUEST_KERNEL}, ${KRUN_MEM_DESC}, ${KRUN_CPU_DESC}"
        if [[ -n "$KRUN_NESTED" ]]; then
          echo "WARNING:   this host is itself a virtual machine (${KRUN_NESTED}); nested krun is untested and may be unstable."
        fi
      fi
      echo "Waiting for CLI session to start..."
      } | _console_launcher
      # Grace period for the container entrypoint to bring up the tmux
      # session before we try to attach to it.
      readonly STARTUP_GRACE_SECONDS=3
      sleep "${STARTUP_GRACE_SECONDS}"

      # The container may have died during the grace period (bad flag, OOM,
      # unreadable mount, failed entrypoint). Detect that BEFORE attaching or
      # tailing, and surface the exit code plus the captured logs — otherwise
      # the user only sees an opaque runtime error.
      CONTAINER_STATE=$("$RUNTIME" inspect -f '{{ "{{" }}.State.Running{{ "}}" }}' "${CONTAINER_NAME}" 2>/dev/null || echo "missing")
      if [[ "$CONTAINER_STATE" != "true" ]]; then
        # Auto-detected docker failed on a permission error (UID mapping): fall
        # back to podman once, with a one-line reason. Never overrides an
        # explicit HIVE_CONTAINER_RUNTIME, and cannot loop.
        if [[ "$RUNTIME" == "docker" && -z "{{container_runtime}}" && -z "${HIVE_RUNTIME_FALLBACK:-}" ]] \
           && command -v podman >/dev/null 2>&1 \
           && "$RUNTIME" logs "${CONTAINER_NAME}" 2>&1 | grep -q 'Permission denied'; then
          echo "docker failed with 'Permission denied' on the mounted config (UID mapping); retrying with podman."
          cleanup_container
          trap - EXIT
          trap - INT TERM
          HIVE_CONTAINER_RUNTIME=podman HIVE_RUNTIME_FALLBACK=1 \
            exec "{{just_executable()}}" --justfile "{{justfile()}}" contribute-hive "{{backend}}" "{{mode}}"
        fi
        CONTAINER_EXIT=$("$RUNTIME" inspect -f '{{ "{{" }}.State.ExitCode{{ "}}" }}' "${CONTAINER_NAME}" 2>/dev/null || echo "unknown")
        CONTAINER_LOGS="$("$RUNTIME" logs "${CONTAINER_NAME}" 2>&1 || echo "(no logs captured)")"
        # #22606: this is the launcher's own failure output for a startup that
        # never reached the relay (the "CLI not found" case below included), so
        # it goes through _console_launcher too — otherwise an opted-in hive's
        # spool is silent on exactly the runs most worth diagnosing.
        {
        echo ""
        echo "ERROR: the contributor container exited during startup."
        echo "  Container: ${CONTAINER_NAME}"
        echo "  Runtime:   ${RUNTIME}"
        echo "  Exit code: ${CONTAINER_EXIT}"
        report_container_termination "$CONTAINER_EXIT"
        echo ""
        echo "── Container logs ──"
        echo "${CONTAINER_LOGS}"
        echo "────────────────────"
        echo ""
        # Name the cause the logs already prove rather than guessing at auth.
        # The entrypoint's `<backend> CLI not found.` means the IMAGE does not
        # ship that CLI (#7661: omp, before src/Dockerfile.contributor carried
        # it). The host copy that `just contribute-setup <backend>` probed is
        # not mounted into the container, so "re-run contribute-setup" is the
        # wrong advice — it passes again and changes nothing. The remedy is a
        # newer image, or local mode, which is what does use the host CLI.
        # Matched on the shared "CLI not found." line so an OLDER image whose
        # entrypoint predates the fuller message still gets the right cause.
        if [[ "${CONTAINER_LOGS}" == *"ERROR: ${BACKEND} CLI not found."* ]]; then
          echo "Cause: the image ({{hive_image}}) does not ship the ${BACKEND} CLI, so"
          echo "  container mode cannot run it. The ${BACKEND} on this host — the one"
          echo "  'just contribute-setup ${BACKEND}' checked — is not visible inside the container."
          echo "  * use an image that ships it: each run pulls {{hive_image}} unless HIVE_SKIP_PULL=true,"
          echo "    so re-run once a build carrying ${BACKEND} has been published"
          # shellcheck source=config/backends.conf disable=SC1091
          source "$(pwd)/config/backends.conf" 2>/dev/null || true
          _UNCONFINED_VAR=""
          if declare -F unconfined_local_backend_env_var >/dev/null 2>&1; then
            _UNCONFINED_VAR="$(unconfined_local_backend_env_var "${BACKEND}")"
          fi
          if [[ -n "${_UNCONFINED_VAR}" ]]; then
            echo "  * or use the host CLI, with no sandbox (see docs/backend-setup.md):"
            echo "      ${_UNCONFINED_VAR}=1 just contribute-hive ${BACKEND} local"
          else
            echo "  * or use the host CLI: just contribute-hive ${BACKEND} local"
          fi
        else
          echo "Common causes:"
          echo "  * GH_TOKEN empty/expired  — re-run: just contribute-setup {{backend}}"
          echo "  * config mounts unreadable (rootless docker/podman UID mapping)"
          echo "  * missing HIVE_REGISTRATION_TOKEN"
        fi
        echo ""
        echo "Re-run with HIVE_KEEP_CONTAINER=true to keep the container for inspection."
        } | _console_launcher
        if [[ "${HIVE_KEEP_CONTAINER:-}" == "true" ]]; then
          trap - EXIT
          trap - INT TERM
          echo "Container kept: ${RUNTIME} logs ${CONTAINER_NAME}" | _console_launcher
        fi
        exit 1
      fi

      # #7922: while the container runs, copy back an OAuth credential its omp
      # refreshed, so the window in which the host holds a revoked refresh
      # token is minutes rather than the whole run — a second container
      # launched from this host meanwhile, or the host's own omp, would
      # otherwise stage/refresh the dead token. The staged store is a bind
      # mount, so the host reads it in place. This is the same --sync-back
      # cleanup_container runs at exit, with the same narrowing (only the
      # selected provider's existing row, only when strictly newer); its
      # per-pass status line is dropped here so it does not interleave with
      # the relay logs below, and only a failure is reported. Set
      # HIVE_OMP_CREDENTIAL_SYNC_SECONDS to change the cadence, or to 0 to
      # sync only at exit (cleanup_container).
      if [[ "${BACKEND}" == "omp" && -f "${CLI_STAGE}/.omp/agent/agent.db" ]]; then
        OMP_SYNC_SECONDS="${HIVE_OMP_CREDENTIAL_SYNC_SECONDS:-300}"
        if [[ "${OMP_SYNC_SECONDS}" =~ ^[0-9]+$ && "${OMP_SYNC_SECONDS}" -gt 0 ]]; then
          (
            while sleep "${OMP_SYNC_SECONDS}"; do
              node bin/omp-backend.js --sync-back "${HOME}/.omp" "${CLI_STAGE}/.omp" "${AGENT_MODEL:-}" >/dev/null \
                || echo "⚠  could not write the container's refreshed omp sign-in back to ${HOME}/.omp; if omp on the host now fails to refresh, run omp and /login again (#7922)." >&2
            done
          ) &
          OMP_SYNC_PID=$!
        fi
      fi

      # #22412: the container holds the host's Claude access token only, never
      # its refresh token (#22403), so a task that outlives that token would
      # stop at "Login expired". While the container runs, poll the host's
      # ~/.claude/.credentials.json and, when it holds a newer access token
      # (the host's Claude Code refreshed it), rewrite the staged copy in the
      # same refresh-less form, atomically and 0600. The staged ~/.claude is a
      # directory bind mount, so the rename is visible in the container, and
      # Claude Code there rereads .credentials.json when its mtime changes.
      # Each re-stage prints one audit line with the new expiry and no token.
      # The launcher never refreshes the host's login itself: when the staged
      # token nears expiry and the host has nothing newer, it says so ahead of
      # time and names the fix. HIVE_CLAUDE_RESTAGE_SECONDS sets the cadence
      # (default 60; 0 turns re-staging off), HIVE_CLAUDE_RESTAGE_WARN_SECONDS
      # how early to warn (default 600).
      if [[ "${BACKEND}" == "claude" && -f "${CLI_STAGE}/.claude/.credentials.json" ]]; then
        CLAUDE_RESTAGE_SECONDS="${HIVE_CLAUDE_RESTAGE_SECONDS:-60}"
        CLAUDE_RESTAGE_WARN_SECONDS="${HIVE_CLAUDE_RESTAGE_WARN_SECONDS:-600}"
        [[ "${CLAUDE_RESTAGE_WARN_SECONDS}" =~ ^[0-9]+$ ]] || CLAUDE_RESTAGE_WARN_SECONDS=600
        if [[ -n "${DOCKER_ROOTLESS}" ]]; then
          # The staged tree is owned by the daemon's user namespace here, so
          # the host user cannot write into it.
          echo "Re-stage: off under rootless Docker; restart the instance to re-stage the host's Claude login (#22412)"
        elif [[ "${CLAUDE_RESTAGE_SECONDS}" =~ ^[0-9]+$ && "${CLAUDE_RESTAGE_SECONDS}" -gt 0 ]]; then
          claude_restage_watch "${HOME}/.claude/.credentials.json" "${CLI_STAGE}/.claude/.credentials.json" \
            "${CLAUDE_RESTAGE_SECONDS}" "${CLAUDE_RESTAGE_WARN_SECONDS}" &
          CLAUDE_RESTAGE_PID=$!
          echo "Re-stage: the host's Claude login is checked every ${CLAUDE_RESTAGE_SECONDS}s and a newer access token is re-staged into the container (#22412)"
        else
          echo "Re-stage: off (HIVE_CLAUDE_RESTAGE_SECONDS=${CLAUDE_RESTAGE_SECONDS}); restart the instance to re-stage the host's Claude login"
        fi
      fi

      echo "Watch it: just contribute-watch"
      # Open the CLI session in a new terminal window
      if [[ "$KRUN_MODE" == "true" && "${CONTRIBUTOR_MODE:-}" == "headless" ]]; then
        # The krun handler refuses `podman exec`, so there is nothing to
        # attach to; headless status arrives in the relay logs below.
        echo ""
        echo "Attach:    none in krun mode (headless; the krun handler refuses exec). Interactive krun mode: #12202."
      elif [[ "$KRUN_MODE" == "true" ]]; then
        # Interactive krun mode (#12202): the entrypoint puts the tmux session
        # on the VM console, so attach to the container itself. No exec route
        # and no tmux hint: the krun handler refuses exec.
        echo ""
        echo "Attach to the CLI session through the microVM console with:"
        echo "  ${RUNTIME} attach ${CONTAINER_NAME}"
        echo "Detach:    Ctrl-P Ctrl-Q (the contributor keeps running; attach again to return)."
        echo "           Do not leave with Ctrl-C or Ctrl-D: those keys go to the session."
      elif [[ "${CONTRIBUTOR_MODE:-}" == "headless" ]]; then
        # Headless has no tmux session to attach to; the relay logs below are the view.
        echo ""
        echo "Headless mode: no tmux session to attach to."
      else
        ATTACH_CMD="${RUNTIME} exec -it ${CONTAINER_NAME} tmux attach -t contributor"
        if [[ "$OSTYPE" == "darwin"* ]]; then
          # Detect iTerm via System Events rather than pgrep. On macOS the
          # iTerm process's comm is the full bundle path
          # (/Applications/iTerm.app/Contents/MacOS/iTerm2), so `pgrep -x iTerm2`
          # anchors against that path and NEVER matches — every iTerm user
          # silently fell through to Terminal.app. System Events reports the
          # application name ("iTerm2"), which is what we actually want.
          TAB_OPENED=true
          RUNNING_APPS=$(osascript -e 'tell application "System Events" to get name of every application process whose background only is false' 2>/dev/null || echo "")
          if [[ "$RUNNING_APPS" == *"iTerm"* ]]; then
            # iTerm may be running with no open window, in which case
            # `tell current window` errors — fall back to creating a window.
            osascript -e "tell application \"iTerm2\"
              if (count of windows) = 0 then
                create window with default profile command \"${ATTACH_CMD}\"
              else
                tell current window to create tab with default profile command \"${ATTACH_CMD}\"
              end if
            end tell" >/dev/null 2>&1 || {
              TAB_OPENED=false
              echo "WARNING: could not open an iTerm tab; attach manually with:"
              echo "  ${ATTACH_CMD}"
            }
          else
            osascript -e "tell application \"Terminal\" to do script \"${ATTACH_CMD}\"" >/dev/null 2>&1 || {
              TAB_OPENED=false
              echo "WARNING: could not open a Terminal window; attach manually with:"
              echo "  ${ATTACH_CMD}"
            }
          fi
          if [[ "$TAB_OPENED" == "true" ]]; then
            echo ""
            echo "✓ CLI session opened in a new terminal tab."
          fi
        else
          echo ""
          echo "Attach to the CLI session with:"
          echo "  ${ATTACH_CMD}"
        fi
      fi

      # #26601: opt-in auto-update for a container relay. HIVE_RELAY_AUTO_UPDATE
      # is the switch the relay's own auto-update (of a git checkout) already
      # reads. In a container the relay runs from the image, so the launcher
      # watches the image instead: see bin/relay-image-update.sh. The cadence
      # is HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS (default 15 minutes, at least 60
      # seconds), the variable the relay reads too.
      case "$(printf '%s' "${HIVE_RELAY_AUTO_UPDATE:-}" | tr '[:upper:]' '[:lower:]')" in
        1|true|yes|on)
          IMAGE_UPDATE_SECONDS="${HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS:-900000}"
          [[ "${IMAGE_UPDATE_SECONDS}" =~ ^[0-9]+$ ]] || IMAGE_UPDATE_SECONDS=900000
          # 10#: a zero-padded value like 090000 is decimal, not octal, so the
          # arithmetic cannot abort a launch that has already started its
          # container (#26601).
          IMAGE_UPDATE_SECONDS=$(( 10#${IMAGE_UPDATE_SECONDS} / 1000 ))
          (( IMAGE_UPDATE_SECONDS >= 60 )) || IMAGE_UPDATE_SECONDS=60
          if [[ "$KRUN_MODE" == "true" ]]; then
            echo "Auto-update: off in krun mode; restart the relay to move to a newer image (#26601)"
          elif [[ -n "${DOCKER_ROOTLESS}" ]]; then
            echo "Auto-update: off under rootless Docker; restart the relay to move to a newer image (#26601)"
          elif [[ "${HIVE_SKIP_PULL:-}" == "true" ]]; then
            echo "Auto-update: off while HIVE_SKIP_PULL=true keeps the local image (#26601)"
          elif ! command -v jq >/dev/null 2>&1; then
            echo "Auto-update: off, jq is not installed on this host (#26601)"
          elif source "{{justfile_directory()}}/bin/relay-image-update.sh" 2>/dev/null; then
            IMAGE_UPDATE_MARKER="${CLI_STAGE}/.relay-image-update-restart"
            relay_image_update_watch "$RUNTIME" "{{hive_image}}" "${CONTAINER_NAME}" \
              "${CONFIG_MOUNT_SRC}/relay-status.json" "${CONFIG_MOUNT_SRC}/relay-control.json" \
              "${IMAGE_UPDATE_MARKER}" "${IMAGE_UPDATE_SECONDS}" &
            IMAGE_UPDATE_PID=$!
            echo "Auto-update: {{hive_image}} is checked every ${IMAGE_UPDATE_SECONDS}s; on a newer image the relay finishes its task, then restarts on it (#26601)"
          else
            echo "Auto-update: off, bin/relay-image-update.sh could not be loaded (#26601)"
          fi
          ;;
      esac

      echo ""
      if [[ "$KRUN_MODE" == "true" && "${CONTRIBUTOR_MODE:-}" != "headless" ]]; then
        # The console is a TTY drawn by tmux, so `logs -f` would replay the
        # session's screen here; wait for the container instead.
        echo "Waiting for the contributor to stop (Ctrl-C here stops and removes it)..."
        "$RUNTIME" wait "${CONTAINER_NAME}" >/dev/null 2>&1 || true
      else
        echo "Relay logs:"
        # `logs -f` returns when the container stops. Don't let a non-zero
        # status from it kill the recipe under `set -e` — we want to report the
        # container's own exit code, which is the useful signal.
        "$RUNTIME" logs -f "${CONTAINER_NAME}" 2>&1 || true
      fi
      # Auto-update restart (#26601): the image watcher stopped the container
      # to move it to a newer image. Clean up as for any stop, bring this
      # checkout up to date when that is a plain fast-forward, and start the
      # launcher again; it pulls the image and runs the new one. The version
      # check is skipped for that start so an unattended restart is never
      # refused: the checkout was just fast-forwarded, or is left as it is and
      # the line above says why.
      if [[ -n "${IMAGE_UPDATE_MARKER}" && -e "${IMAGE_UPDATE_MARKER}" ]]; then
        echo "Auto-update: restarting this relay on the new contributor image."
        cleanup_container
        trap - EXIT
        trap - INT TERM
        if [[ -n "$(git -C "{{justfile_directory()}}" status --porcelain --untracked-files=no 2>/dev/null)" ]]; then
          echo "Auto-update: the hive checkout has local changes; it is not updated."
        elif ! git -C "{{justfile_directory()}}" pull --ff-only --quiet 2>/dev/null; then
          echo "Auto-update: the hive checkout could not be fast-forwarded; restarting from it as it is."
        fi
        # #28226: `exec just` would replace only this shell. The `just` that
        # started it would wait for the new one, leaving one more process and
        # temp folder behind on every update. So the updated checkout's `just`
        # only writes its launcher script, and this shell runs that instead.
        NEXT_LAUNCHER="$0.next"
        RENDER_STATUS=0
        export HIVE_RELAY_IMAGE_UPDATE_RESTART=1
        HIVE_SKIP_VERSION_CHECK=true HIVE_LAUNCHER_RENDER="${NEXT_LAUNCHER}" \
          "{{just_executable()}}" --justfile "{{justfile()}}" contribute-hive "{{backend}}" "{{mode}}" || RENDER_STATUS=$?
        # No script: it failed, or the checkout has no render step and the call
        # above ran the whole relay. Either way its status is this launcher's.
        if (( RENDER_STATUS != 0 )) || [[ ! -f "${NEXT_LAUNCHER}" ]]; then
          exit "${RENDER_STATUS}"
        fi
        mv -f -- "${NEXT_LAUNCHER}" "$0"
        cd "{{justfile_directory()}}"
        HIVE_SKIP_VERSION_CHECK=true exec bash "$0"
      fi
      FINAL_EXIT=$("$RUNTIME" inspect -f '{{ "{{" }}.State.ExitCode{{ "}}" }}' "${CONTAINER_NAME}" 2>/dev/null || echo "unknown")
      if [[ "$FINAL_EXIT" != "0" && "$FINAL_EXIT" != "unknown" ]]; then
        # #22606: launcher failure output, piped through _console_launcher like
        # the startup-failure report above.
        {
        echo ""
        echo "Container ${CONTAINER_NAME} exited with code ${FINAL_EXIT}."
        report_container_termination "$FINAL_EXIT"
        } | _console_launcher
      fi
    fi

# Start an isolated relay for one named hive profile or relay (#24315). Its
# backend, model and effort are projected into a private config directory and
# win over AGENT_MODEL / AGENT_REASONING_EFFORT exported in this shell; the
# optional arguments select a backend override and execution mode, not a model.
contribute-hive-instance profile backend="" mode="docker":
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
    PROFILE="$(hive_instance_name "{{profile}}")"
    BASE_CONFIG_DIR="{{config_dir}}"
    if [[ ! -f "${BASE_CONFIG_DIR}/gh-auth.env" ]]; then
      echo "Not set up yet. Run: just contribute-setup <cli>"
      exit 1
    fi
    INSTANCE_DIR="$(./bin/hivectl-bootstrap.sh hives instance "$PROFILE")"
    if [[ "$(basename -- "$INSTANCE_DIR")" != "$PROFILE" ]]; then
      echo "ERROR: hivectl projected ${INSTANCE_DIR}, not instances/${PROFILE}; update hivectl." >&2
      exit 1
    fi
    cp -- "${BASE_CONFIG_DIR}/gh-auth.env" "${INSTANCE_DIR}/gh-auth.env"
    chmod 600 "${INSTANCE_DIR}/gh-auth.env"
    # #24539: a sign-in stored by `hivectl contribute github-sign-in` follows
    # gh-auth.env into the instance, so contribute-hive mounts it for the
    # container's gh; after a sign-out the instance copy goes too.
    if [[ -f "${BASE_CONFIG_DIR}/gh/hosts.yml" ]]; then
      mkdir -p -- "${INSTANCE_DIR}/gh"
      chmod 700 "${INSTANCE_DIR}/gh"
      cp -- "${BASE_CONFIG_DIR}/gh/hosts.yml" "${INSTANCE_DIR}/gh/hosts.yml"
      chmod 600 "${INSTANCE_DIR}/gh/hosts.yml"
    else
      rm -f -- "${INSTANCE_DIR}/gh/hosts.yml"
    fi
    # #24866: `hivectl relay start --quota-reserve N` sets this run's reserve.
    # The projection above is rewritten on every launch, so the override lasts
    # for this run only and the relay's saved reserve is left as it is.
    if [[ -n "${HIVE_RELAY_QUOTA_RESERVE_PCT:-}" ]]; then
      _reserve="${HIVE_RELAY_QUOTA_RESERVE_PCT}"
      if [[ ! "$_reserve" =~ ^[0-9]+$ ]] || (( 10#$_reserve > 100 )); then
        echo "ERROR: HIVE_RELAY_QUOTA_RESERVE_PCT must be a whole percentage from 0 to 100, got '${_reserve}'." >&2
        exit 1
      fi
      _env_tmp="$(mktemp "${INSTANCE_DIR}/contributor.env.XXXXXX")"
      chmod 600 "$_env_tmp"
      # grep exits 1 when no line is left (nothing to keep); 2 is a read error,
      # which must not install a contributor.env holding only the reserve.
      _grep_rc=0
      grep -v '^HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=' "${INSTANCE_DIR}/contributor.env" > "$_env_tmp" || _grep_rc=$?
      if (( _grep_rc > 1 )); then
        rm -f -- "$_env_tmp"
        echo "ERROR: could not read ${INSTANCE_DIR}/contributor.env to apply HIVE_RELAY_QUOTA_RESERVE_PCT." >&2
        exit 1
      fi
      printf 'HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=%s\n' "$((10#$_reserve))" >> "$_env_tmp"
      mv -- "$_env_tmp" "${INSTANCE_DIR}/contributor.env"
    fi
    # contribute-hive lets the environment override contributor.env; a relay's
    # own model and effort must not be replaced by whatever this shell exports.
    # Bob picks its own model: with none saved, the shell's must not stand in,
    # or the relay reports it to the hub as Bob's.
    if [[ -z "{{backend}}" || "{{backend}}" == "bob" ]] && grep -qx 'AGENT_BACKEND=bob' "${INSTANCE_DIR}/contributor.env"; then
      unset AGENT_MODEL
    fi
    # HIVE_RELAY_AUTO_UPDATE rides along (#28142): the projection writes the
    # relay's saved auto-update choice, and the container branch below reads it
    # from the environment. Only a saved choice is exported, so a relay whose
    # choice was never saved keeps whatever this shell sets by hand.
    while IFS='=' read -r _key _value; do
      case "$_key" in
        AGENT_MODEL|AGENT_REASONING_EFFORT|HIVE_RELAY_AUTO_UPDATE) export "${_key}=${_value}" ;;
      esac
    done < "${INSTANCE_DIR}/contributor.env"
    HIVE_CONTRIBUTOR_CONFIG_DIR="${INSTANCE_DIR}" \
      HIVE_CONTRIBUTOR_INSTANCE="${PROFILE}" \
      just contribute-hive "{{backend}}" "{{mode}}"

# Run COUNT copies of one saved relay in the background, each in its own
# container. Run it again with another number to scale; 0 stops them all.
contribute-relays profile count="1":
    #!/usr/bin/env bash
    set -euo pipefail
    export HIVE_JUSTFILE="{{justfile()}}"
    if [[ "{{count}}" == "0" ]]; then
      exec ./bin/hivectl-bootstrap.sh relay stop "{{profile}}"
    fi
    exec ./bin/hivectl-bootstrap.sh relay start "{{profile}}" --count "{{count}}"

# Follow the relay logs of a saved relay and all its copies as one stream.
# Ctrl-C stops the view, not the relays.
contribute-logs profile tail="20":
    @./bin/hivectl-bootstrap.sh relay logs "{{profile}}" --tail "{{tail}}"

# List every relay running on this machine, copies included, with its state and
# current task.
contribute-list:
    @./bin/hivectl-bootstrap.sh relay list

# Check hub status and your contributor profile
contribute-status instance="":
    #!/usr/bin/env bash
    set -euo pipefail
    CONFIG_DIR="{{config_dir}}"
    if [[ -n "{{instance}}" ]]; then
      source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
      INSTANCE="$(hive_instance_name "{{instance}}")"
      CONFIG_DIR="${CONFIG_DIR}/instances/${INSTANCE}"
    fi
    # Resolve the hub from contributor.env BEFORE deriving any URL from it.
    # {{hive_hub}} is just's PARSE-time value and cannot see the config file this
    # recipe sources, so every query below used to go to the built-in default hub
    # while reporting a CONTRIBUTOR_ID that only exists on the configured one —
    # a guaranteed 404 ("Could not fetch profile") for anyone on a hosted spoke.
    CONTRIBUTOR_ID=""
    if [[ -f "${CONFIG_DIR}/contributor.env" ]]; then
      # shellcheck source=/dev/null
      source "${CONFIG_DIR}/contributor.env"
    fi
    HIVE_HUB="${HIVE_HUB:-{{hive_hub}}}"
    # HIVE_HUB and CONTRIBUTOR_ID are comma-separated and POSITION-ALIGNED
    # (hub[i] ↔ id[i]) for a contributor registered with more than one hub — the
    # same convention contributor.env documents and the relay already honors. Walk
    # them together rather than reporting only the first.
    IFS=',' read -r -a _HUBS <<< "${HIVE_HUB}"
    IFS=',' read -r -a _IDS <<< "${CONTRIBUTOR_ID}"
    for i in "${!_HUBS[@]}"; do
      HUB_HTTP=$(echo "${_HUBS[$i]}" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
      echo "=== Hub Status (${HUB_HTTP}) ==="
      curl -sf "${HUB_HTTP}/api/contribute/status" 2>/dev/null | jq . || echo "Hub unreachable at ${HUB_HTTP}"
      if [[ -n "${_IDS[$i]:-}" ]]; then
        echo ""
        echo "=== Your Profile (${_IDS[$i]}) ==="
        # /api/contributors/{id} is auth-gated and answers an unauthenticated
        # request with a 302 to the login page. `curl -f` only fails on >=400,
        # so a redirect used to pass the guard, feed nginx's HTML to jq, leak
        # jq's parse error to the terminal, and blame the fetch ("Could not
        # fetch profile") for what is really a missing login (#6542). Read the
        # status code explicitly and name each failure for what it is; jq only
        # ever sees a 200 body.
        PROFILE_RESP=$(curl -s -w '\n%{http_code}' "${HUB_HTTP}/api/contributors/${_IDS[$i]}" 2>/dev/null) || PROFILE_RESP=""
        PROFILE_CODE="${PROFILE_RESP##*$'\n'}"
        PROFILE_BODY="${PROFILE_RESP%$'\n'*}"
        if [[ "$PROFILE_CODE" == "200" ]]; then
          jq . <<< "$PROFILE_BODY" 2>/dev/null || echo "Could not parse profile response"
        elif [[ "$PROFILE_CODE" == 3?? || "$PROFILE_CODE" == "401" || "$PROFILE_CODE" == "403" ]]; then
          echo "Not logged in — sign in at ${HUB_HTTP}/sso to see your profile"
        else
          echo "Could not fetch profile (HTTP ${PROFILE_CODE:-no response})"
        fi
      fi
      echo ""
    done

# Watch and steer your running contributor (session, relay log, attach).
contribute-watch instance="":
    #!/usr/bin/env bash
    set -euo pipefail
    if [[ -n "{{instance}}" ]]; then
      source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
      INSTANCE="$(hive_instance_name "{{instance}}")"
      export HIVE_CONTRIBUTOR_CONFIG_DIR="{{config_dir}}/instances/${INSTANCE}"
    fi
    exec ./bin/hivectl-bootstrap.sh tui --watch

# Read instance-scoped profile activity, audit, or other hives commands.
contribute-hive-instance-command instance *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
    INSTANCE="$(hive_instance_name "{{instance}}")"
    export HIVE_CONTRIBUTOR_CONFIG_DIR="{{config_dir}}/instances/${INSTANCE}"
    exec ./bin/hivectl-bootstrap.sh hives {{ARGS}}

# Configure where your contributor works (Hives overlay).
contribute-tui:
    #!/usr/bin/env bash
    set -euo pipefail
    # The overlay starts and stops relays through this Justfile (#24315).
    export HIVE_JUSTFILE="{{justfile()}}"
    exec ./bin/hivectl-bootstrap.sh tui --hives

# Manage your named hive profiles: list (default), add, use, rename, remove
contribute-hives *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    # Usage: just contribute-hives                      # same as: hivectl hives list
    #        just contribute-hives use acme
    #        just contribute-hives add acme --hub wss://acme.example/contribute
    #
    # An alias, not a reimplementation (#8097). The profiles live in
    # {{config_dir}}/profiles.yml and contributor.env is generated from them;
    # `hivectl hives` owns that logic. The shared bootstrap script preserves the
    # existing HIVECTL -> ./bin -> user/system/PATH resolution order and stages a
    # matching checkout-local binary from the Hive image when needed.
    if [[ -z "{{ARGS}}" ]]; then
      exec ./bin/hivectl-bootstrap.sh hives list
    fi
    exec ./bin/hivectl-bootstrap.sh hives {{ARGS}}

# Browse available Hive projects to contribute to
contribute-browse:
    #!/usr/bin/env bash
    set -euo pipefail
    HUB_HTTP=$(echo "{{hive_hub}}" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
    echo "=== Available Hives ==="
    echo ""
    curl -sf "${HUB_HTTP}/api/registry" 2>/dev/null | jq -r '.hives[] | "  \(.name) (ACMM \(.acmmLevel))\n    Dashboard: \(.dashboardUrl // "N/A")\n    Contributors: \(.activeContributors // 0) active\n    Issues: \(.actionableIssues // 0) / PRs: \(.actionablePRs // 0)\n"' || echo "Could not reach registry at ${HUB_HTTP}"

# Call a specific hive's authenticated API
# Set HIVE_HUB to target a specific hive (see 'just contribute-browse')
# Usage: HIVE_HUB=ws://host:port/contribute just hive-api /status
#        just hive-api /me
#        just hive-api /contributors
#        just hive-api /activity
#        just hive-api /knowledge
hive-api endpoint="/status":
    #!/usr/bin/env bash
    set -euo pipefail
    HUB_HTTP=$(echo "{{hive_hub}}" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
    TOKEN=$(gh auth token 2>/dev/null || echo "")
    if [[ -z "$TOKEN" ]]; then
      echo "ERROR: Not authenticated. Run: gh auth login"
      exit 1
    fi
    ENDPOINT="{{endpoint}}"
    [[ "$ENDPOINT" != /* ]] && ENDPOINT="/$ENDPOINT"
    curl -sf -H "Authorization: Bearer ${TOKEN}" "${HUB_HTTP}/api/v1${ENDPOINT}" 2>&1 | python3 -m json.tool 2>/dev/null || curl -sf -H "Authorization: Bearer ${TOKEN}" "${HUB_HTTP}/api/v1${ENDPOINT}" 2>&1
    echo ""

# Open the API docs in your browser
hive-api-docs:
    #!/usr/bin/env bash
    HUB_HTTP=$(echo "{{hive_hub}}" | sed 's|^wss://|https://|;s|^ws://|http://|;s|/contribute$||')
    open "${HUB_HTTP}/api/docs" 2>/dev/null || echo "Visit: ${HUB_HTTP}/api/docs"

# Stop contributing (if running in background)
contribute-stop instance="":
    #!/usr/bin/env bash
    if [[ -n "{{instance}}" ]]; then
      set -euo pipefail
      source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
      INSTANCE="$(hive_instance_name "{{instance}}")"
      INSTANCE_CONTAINER="hive-contributor-${INSTANCE}"
      INSTANCE_CONFIG_DIR="{{config_dir}}/instances/${INSTANCE}"
      STOPPED=false
      for RT in docker podman; do
        command -v "$RT" >/dev/null 2>&1 || continue
        if "$RT" inspect "$INSTANCE_CONTAINER" >/dev/null 2>&1; then
          if [[ "$RT" == "podman" ]] \
            && [[ "$("$RT" inspect --format '{{ "{{" }}.OCIRuntime{{ "}}" }}' "$INSTANCE_CONTAINER" 2>/dev/null || true)" == "krun" ]]; then
            if "$RT" rm -f "$INSTANCE_CONTAINER" >/dev/null 2>&1; then
              rm -f "${INSTANCE_CONFIG_DIR}"/contributor-relay*.pid "${INSTANCE_CONFIG_DIR}/contributor-gh-token.cache"
              STOPPED=true
            fi
          else
            "$RT" stop "$INSTANCE_CONTAINER" >/dev/null 2>&1 && STOPPED=true
          fi
        fi
      done
      # Every recorded instance has its own record; stop them all.
      if hive_stop_local_relays "$INSTANCE_CONFIG_DIR"; then STOPPED=true; fi
      $STOPPED && echo "Stopped instance {{instance}}." || echo "Instance {{instance}} is not running."
      hive_report_running_copies "$INSTANCE"
      exit 0
    fi
    # Stop contributor containers under whichever runtimes are installed.
    STOPPED=false
    for RT in docker podman; do
      command -v "$RT" >/dev/null 2>&1 || continue
      NAMES=$("$RT" ps --filter "name=hive-contributor-" --format '{{ "{{" }}.Names{{ "}}" }}' 2>/dev/null || true)
      if [[ -n "$NAMES" ]]; then
        echo "$NAMES" | xargs -r "$RT" stop 2>/dev/null && STOPPED=true
      fi
    done
    # And local-mode relays (#14833): they run no container, and each instance's
    # contributor-relay.<instance>.pid is the only record that it exists.
    source "{{justfile_directory()}}/bin/contributor-local-relay.sh"
    if hive_stop_local_relays; then
      STOPPED=true
    fi
    $STOPPED && echo "Stopped." || echo "Not running."
    # krun contributors (#12199): the stop signal never reaches the guest, so
    # the relay's SIGTERM cleanup (token cache, PID record) does not run.
    # Remove every contributor container podman reports ran under krun —
    # running or stopped — which also ends its VMM and deletes the token
    # cache with the container, then drop the stale relay PID record.
    if command -v podman >/dev/null 2>&1; then
      KRUN_REMOVED=false
      ALL_NAMES=$(podman ps -a --filter "name=hive-contributor-" --format '{{ "{{" }}.Names{{ "}}" }}' 2>/dev/null || true)
      for NAME in $ALL_NAMES; do
        OCI_RT=$(podman inspect --format '{{ "{{" }}.OCIRuntime{{ "}}" }}' "$NAME" 2>/dev/null || true)
        if [[ "$OCI_RT" == "krun" ]]; then
          podman rm -f "$NAME" >/dev/null 2>&1 && KRUN_REMOVED=true
        fi
      done
      if $KRUN_REMOVED; then
        rm -f "{{config_dir}}"/contributor-relay*.pid
        echo "Removed krun contributor containers and the relay PID records."
      fi
    fi

# Scoped contributor quota-guard controls (hivecommons/hive#6953).
#
# When the quota guard holds new work, these reach the RUNNING relay even when it
# is detached (a container, a K8s pod, a background process) by dropping a scoped
# override into the shared pool directory the relay reads on every guard check.
# The relay must be launched with HIVE_CONTRIBUTOR_QUOTA_POOL_DIR set for the
# command path to reach it; this recipe honours the same variable.
#
# Usage: just contribute-quota continue-once
#        just contribute-quota continue-until-reset
#        just contribute-quota disable-session
#        just contribute-quota pause-until-reset
#        just contribute-quota resume
#        just contribute-quota status
contribute-quota action="status":
    #!/usr/bin/env bash
    set -euo pipefail
    # Inherit the relay's own pool/account/backend config from contributor.env so
    # the derived pool key matches the running relay, not a parse-time default.
    # set -a exports it to the node process below: contributor.env has no
    # `export` lines, so a plain source left the pool dir, account and backend
    # behind in this shell and the control wrote under the wrong pool key.
    if [[ -f "{{config_dir}}/contributor.env" ]]; then
      set -a
      # shellcheck source=/dev/null
      source "{{config_dir}}/contributor.env"
      set +a
    fi
    SCRIPT_DIR="{{justfile_directory()}}"
    node "${SCRIPT_DIR}/bin/contributor-quota-control.js" "{{action}}"

# Start the contributor relay in standby mode. It authenticates, declares
# standby_v1, and stays connected without requesting ordinary work.
contribute-standby backend="" mode="docker":
    #!/usr/bin/env bash
    export HIVE_STANDBY=1
    just contribute-hive "{{backend}}" "{{mode}}"


# Print manifests for a reviewer ClankeR whose credentials stay outside the pod
# that runs model-written code (opt-in; src/docs/clanker-isolation.md): a
# broker pod holding the Secret, a task pod holding none, and a NetworkPolicy
# that makes the broker the task's only destination. Reads HIVE_URL,
# HIVE_BROKER_MODEL_URL and HIVE_BROKER_REPOS; see bin/clanker-brokered-k8s.sh.
# Usage: just contribute-k8s-brokered                 (default namespace: hive-clanker)
#        just contribute-k8s-brokered my-namespace >manifests.yaml
contribute-k8s-brokered namespace="hive-clanker":
    #!/usr/bin/env bash
    set -euo pipefail
    exec bash "{{justfile_directory()}}/bin/clanker-brokered-k8s.sh" "{{namespace}}"

# Generate a BROKERED contributor relay workload (hivecommons/hive#26330; the
# relay half of src/docs/clanker-isolation.md): a broker pod whose relay
# container keeps the websocket and every credential, and task pods that run
# the coding CLI holding none. Opt-in; a relay that does not set
# HIVE_CONTRIBUTOR_REMOTE_TASKS=1 is unchanged. Reads HIVE_HUB and
# HIVE_BROKER_MODEL_URL; see bin/clanker-relay-brokered-k8s.sh.
# Usage: just contribute-k8s-brokered-relay            (default namespace: hive-clanker)
#        just contribute-k8s-brokered-relay my-namespace >manifests.yaml
contribute-k8s-brokered-relay namespace="hive-clanker":
    #!/usr/bin/env bash
    set -euo pipefail
    exec bash "{{justfile_directory()}}/bin/clanker-relay-brokered-k8s.sh" "{{namespace}}"

# Print ONE Kubernetes worker manifest for a Clanker agent role, parametrised
# by the role (hivecommons/hive#26319 step 8: one worker manifest template for
# every role). The role picks the turn adapter: reviewer runs the reviewer
# farm's worker loop, every other role the role-generic lane worker
# (bin/scanner-worker.sh run - a pod runs no relay, so every role works the
# lane pull directly; locally bin/clanker-run.sh starts a relay for the issue
# roles instead), and HIVE_CLANKER_WORKER_KIND=producer emits the one-shot
# producer turn (bin/producer-entrypoint.sh) as a CronJob instead. The
# lane/farm pods run bin/clanker-worker-entrypoint.sh in front of the worker
# loop to stage the agent turn's GitHub credential. The Deployment is named
# and labelled the way src/deploy/clanker-autoscaler expects, so the autoscaler
# can own its replica count. Reads HIVE_URL (required) and the
# HIVE_CLANKER_WORKER_* settings; the Secret is yours, never generated. See
# bin/clanker-worker-k8s.sh and src/docs/clanker-deploy-and-scale.md.
# Usage: just clanker-worker-k8s scanner                   (default namespace: hive-clankers)
#        HIVE_CLANKER_WORKER_REPLICAS=2 just clanker-worker-k8s reviewer >reviewer.yaml
#        HIVE_CLANKER_WORKER_KIND=producer HIVE_CLANKER_PRODUCER_REPOS=org/repo \
#            just clanker-worker-k8s quality >quality.yaml
clanker-worker-k8s role namespace="hive-clankers":
    #!/usr/bin/env bash
    set -euo pipefail
    exec bash "{{justfile_directory()}}/bin/clanker-worker-k8s.sh" "{{role}}" "{{namespace}}"

# Generate a runnable K8s contributor workload (Namespace + ConfigMap + Secret + Deployment)
# Usage: just contribute-k8s                          (default namespace: hive-contributor)
#        just contribute-k8s my-namespace              (custom namespace)
#        just contribute-k8s my-namespace out.yaml     (write to file instead of stdout)
#        just contribute-k8s my-namespace "" v6.480.4  (pin a specific image tag, #2549; default: candidate)
#        HIVE_K8S_ISOLATION=hardened just contribute-k8s   (opt-in locked-down pod and
#                                                       default-deny NetworkPolicy;
#                                                       src/docs/clanker-isolation.md)
#        HIVE_K8S_ISOLATION=hardened HIVE_K8S_EGRESS_FQDN_POLICY=cilium \
#            just contribute-k8s                            (also name the egress hosts
#                                                       exactly in a CiliumNetworkPolicy,
#                                                       for Cilium clusters; #26332)
#
# Unlike the earlier config-only generator, this now ALSO emits a Deployment that
# actually RUNS the contributor relay in HEADLESS mode (kubestellar/hive#2660,
# #2549): a headless pod has no TTY, so it sets CONTRIBUTOR_MODE=headless (the
# interactive tmux path would stall forever waiting on a prompt nobody can type
# into). Applying the output results in a running contributor, not three inert
# config objects. Like before, it PRINTS YAML (or writes a file) and prints an
# apply instruction — it never invokes kubectl itself.
contribute-k8s namespace="hive-contributor" outfile="" image_tag="candidate":
    #!/usr/bin/env bash
    set -euo pipefail

    # ── Constants ──
    readonly CONFIGMAP_NAME="hive-contributor-config"
    readonly SECRET_NAME="hive-contributor-secrets"
    readonly DEPLOYMENT_NAME="hive-contributor"
    readonly ENV_FILE="{{config_dir}}/contributor.env"
    readonly GH_AUTH_FILE="{{config_dir}}/gh-auth.env"
    # Published multi-arch image (.github/workflows/docker.yml build-contributor).
    readonly IMAGE_REPO="ghcr.io/hivecommons/hive-contributor"
    # CONTRIBUTOR_MODE selector values — must match bin/contributor-relay.js.
    readonly MODE_HEADLESS="headless"
    # Where the headless relay writes its coarse lifecycle state as JSON
    # (waiting/working/done/failed). Kept in step with HEADLESS_STATUS_FILE's
    # default in bin/contributor-relay.js; the probe below reads this exact path.
    readonly HEADLESS_STATUS_FILE="/tmp/contributor-headless-status.json"
    # Backends a CLUSTER can run headless. A headless pod on any OTHER backend
    # (bob/pi) refuses work LOUDLY at startup, so we warn here rather than emit
    # a manifest that will crash-loop with no explanation. goose joined this set
    # in #2828 via its `goose run` one-shot sub-command.
    #
    # This is deliberately a SUBSET of HEADLESS_BACKENDS in
    # bin/contributor-relay.js, which lists CLI capability only: agy has a
    # verified print mode (`agy -p`) and runs headless on a HOST, but it
    # authenticates through an interactive Google OAuth flow with no API-key
    # mode, so a pod has no way to sign in. Do NOT add agy here to "resync" the
    # two lists — a pod would start, fail auth, and crash-loop.
    readonly HEADLESS_BACKENDS="claude litellm copilot codex goose cline"
    # Memory sizing: the contributor image is ~2.7GiB unpacked and each task
    # spawns a real coding-CLI + a repo build/test, so requests are deliberately
    # generous. Named here so an operator can see and tune them, not magic YAML.
    readonly MEM_REQUEST="1Gi"
    readonly MEM_LIMIT="{{contributor_memory_limit_gib}}Gi"
    readonly CPU_REQUEST="500m"
    readonly CPU_LIMIT="{{contributor_cpu_limit}}"

    # ── Validate setup exists ──
    if [[ ! -f "$ENV_FILE" ]]; then
      echo "ERROR: $ENV_FILE not found. Run 'just contribute-setup <cli>' first." >&2
      exit 1
    fi

    _REQUESTED_MODEL="${AGENT_MODEL:-}"
    _REQUESTED_EFFORT="${AGENT_REASONING_EFFORT:-}"
    # shellcheck disable=SC1090
    source "$ENV_FILE"
    AGENT_MODEL="${_REQUESTED_MODEL:-${AGENT_MODEL:-}}"
    AGENT_REASONING_EFFORT="${_REQUESTED_EFFORT:-${AGENT_REASONING_EFFORT:-}}"

    # Load GH_TOKEN if available
    GH_TOKEN=""
    if [[ -f "$GH_AUTH_FILE" ]]; then
      # shellcheck disable=SC1090
      source "$GH_AUTH_FILE"
    fi

    NS="{{namespace}}"
    IMAGE_TAG="{{image_tag}}"
    IMAGE="${IMAGE_REPO}:${IMAGE_TAG}"
    BACKEND="${AGENT_BACKEND:-claude}"

    # ── RuntimeClass name check (#12227) ──
    # runtimeClassName must be a DNS-1123 subdomain: lowercase alphanumerics, '-'
    # and '.', starting and ending alphanumeric, at most 253 characters. Refuse
    # before any YAML is built so stdout stays empty on a bad value.
    if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
      if (( ${#HIVE_K8S_RUNTIME_CLASS} > 253 )) \
        || [[ ! "$HIVE_K8S_RUNTIME_CLASS" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$ ]]; then
        echo "ERROR: HIVE_K8S_RUNTIME_CLASS='${HIVE_K8S_RUNTIME_CLASS}' is not a valid RuntimeClass name." >&2
        echo "  Use a DNS-1123 subdomain: lowercase letters, digits, '-' and '.', starting and" >&2
        echo "  ending with a letter or digit, at most 253 characters (e.g. kata-qemu, gvisor)." >&2
        exit 1
      fi
    fi

    # ── Isolation option (opt-in; src/docs/clanker-isolation.md) ──
    # HIVE_K8S_ISOLATION=hardened adds, to the SAME workload: a non-root pod
    # with no service-account token, all capabilities dropped, no privilege
    # escalation, the runtime's default seccomp profile, a read-only root
    # filesystem with scratch volumes, and a default-deny NetworkPolicy. Unset
    # (the default) the manifest is byte for byte what it was. It does NOT move
    # the credentials out of the pod: that is the brokered worker
    # (`just contribute-k8s-brokered`).
    ISOLATION="${HIVE_K8S_ISOLATION:-}"
    case "$ISOLATION" in
      ""|hardened) ;;
      *)
        echo "ERROR: HIVE_K8S_ISOLATION='${ISOLATION}' is not supported. Leave it unset, or set it to: hardened" >&2
        exit 1
        ;;
    esac
    if [[ "$ISOLATION" == "hardened" ]]; then
      # shellcheck source=bin/lib/k8s-isolation.sh
      source "{{justfile_directory()}}/bin/lib/k8s-isolation.sh"
      ISO_DNS_NS="${HIVE_K8S_DNS_NAMESPACE:-$K8S_ISO_DEFAULT_DNS_NAMESPACE}"
      if ! k8s_iso_valid_name "$ISO_DNS_NS"; then
        echo "ERROR: HIVE_K8S_DNS_NAMESPACE='${ISO_DNS_NS}' is not a valid namespace name." >&2
        exit 1
      fi
      if [[ -n "${HIVE_K8S_SERVICE_ACCOUNT:-}" ]] && ! k8s_iso_valid_name "$HIVE_K8S_SERVICE_ACCOUNT"; then
        echo "ERROR: HIVE_K8S_SERVICE_ACCOUNT='${HIVE_K8S_SERVICE_ACCOUNT}' is not a valid ServiceAccount name." >&2
        exit 1
      fi
      if ! k8s_iso_valid_cidrs "${HIVE_K8S_EGRESS_CIDRS:-}"; then
        echo "ERROR: HIVE_K8S_EGRESS_CIDRS must be a comma-separated list of CIDR blocks (e.g. 140.82.112.0/20,203.0.113.7/32)." >&2
        exit 1
      fi
      # Opt-in host-name egress policy (#26332): a CiliumNetworkPolicy naming
      # the destinations exactly, for Cilium clusters. Off unless asked for;
      # mutually exclusive with the address-block list.
      ISO_FQDN_POLICY="${HIVE_K8S_EGRESS_FQDN_POLICY:-}"
      case "$ISO_FQDN_POLICY" in
        "") ;;
        "$K8S_ISO_FQDN_POLICY") ;;
        *)
          echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY='${ISO_FQDN_POLICY}' is not supported. Leave it unset, or set it to: ${K8S_ISO_FQDN_POLICY}" >&2
          exit 1
          ;;
      esac
      if [[ -n "$ISO_FQDN_POLICY" && -n "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
        echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY and HIVE_K8S_EGRESS_CIDRS are mutually exclusive:" >&2
        echo "  name the hosts, or list their address blocks." >&2
        exit 1
      fi
      ISO_FQDN_HOSTS=""
      if [[ -n "$ISO_FQDN_POLICY" ]]; then
        # The relay's destinations by NAME: the hive, GitHub, and the model
        # endpoint. The model endpoint is ANTHROPIC_BASE_URL / a litellm
        # HIVE_LITELLM_ENDPOINT when set, api.anthropic.com for a plain
        # claude backend; goose and cline choose their provider's host from
        # their own configuration, so their host must be named through
        # HIVE_K8S_EGRESS_FQDN_HOSTS. An address literal or an in-cluster
        # name cannot be named by an FQDN rule; those belong in
        # HIVE_K8S_EGRESS_CIDRS.
        ISO_FQDN_MODEL_HOSTS="$({ k8s_iso_url_host "${HIVE_LITELLM_ENDPOINT:-}"; k8s_iso_url_host "${ANTHROPIC_BASE_URL:-}"; } | sort -u | tr '\n' ',')"
        ISO_FQDN_MODEL_HOSTS="${ISO_FQDN_MODEL_HOSTS%,}"
        if [[ -z "$ISO_FQDN_MODEL_HOSTS" && "$BACKEND" == "claude" ]]; then
          ISO_FQDN_MODEL_HOSTS="api.anthropic.com"
        fi
        if [[ -n "${HIVE_K8S_EGRESS_FQDN_HOSTS:-}" ]]; then
          ISO_FQDN_MODEL_HOSTS="${ISO_FQDN_MODEL_HOSTS:+${ISO_FQDN_MODEL_HOSTS},}${HIVE_K8S_EGRESS_FQDN_HOSTS}"
        fi
        if [[ -z "$ISO_FQDN_MODEL_HOSTS" ]]; then
          echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY} cannot name the model endpoint of backend '${BACKEND}'." >&2
          echo "  Set ANTHROPIC_BASE_URL / HIVE_LITELLM_ENDPOINT, or name the provider host in" >&2
          echo "  HIVE_K8S_EGRESS_FQDN_HOSTS (comma-separated), or use HIVE_K8S_EGRESS_CIDRS." >&2
          exit 1
        fi
        # The hive hosts: HIVE_HUB may name more than one hub
        # (comma-separated, one registration token per hub in the same
        # order — see bin/contributor-relay.js), and every hub's host is
        # named. Unset, the relay dials the default public hive
        # ({{hive_hub}}), so that host is named instead. A HIVE_HUB entry
        # this cannot read a host from is refused — the helper names the
        # entry on stderr: with the knob on the standard policy carries no
        # address rule, so a hive the FQDN policy does not name is a hive
        # the pod cannot reach, silently.
        ISO_FQDN_HUB_HOSTS="$(k8s_iso_url_hosts "${HIVE_HUB:-{{hive_hub}}}")" || {
          echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY} cannot name every hub HIVE_HUB lists:" >&2
          echo "  every entry must be an http(s)/ws(s) URL. Set HIVE_HUB to the hubs the relay" >&2
          echo "  will dial, or use HIVE_K8S_EGRESS_CIDRS." >&2
          exit 1
        }
        if [[ -z "${ISO_FQDN_HUB_HOSTS//$'\n'/}" ]]; then
          echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY} cannot name the hive host:" >&2
          echo "  HIVE_HUB='${HIVE_HUB:-}' is not an http(s)/ws(s) URL. Set HIVE_HUB to the hub the relay" >&2
          echo "  will dial, or use HIVE_K8S_EGRESS_CIDRS." >&2
          exit 1
        fi
        ISO_FQDN_HOSTS="$( { printf '%s\n' "$ISO_FQDN_HUB_HOSTS"; printf '%s\n' github.com api.github.com; k8s_iso_print_list "$ISO_FQDN_MODEL_HOSTS"; } | sort -u | tr '\n' ',')"
        ISO_FQDN_HOSTS="${ISO_FQDN_HOSTS%,}"
        while IFS= read -r ISO_FQDN_HOST; do
          [[ -n "$ISO_FQDN_HOST" ]] || continue
          if ! k8s_iso_valid_host "$ISO_FQDN_HOST"; then
            echo "ERROR: HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY} cannot name '${ISO_FQDN_HOST}':" >&2
            echo "  an FQDN rule needs a dotted DNS name of a destination outside the cluster." >&2
            echo "  Use HIVE_K8S_EGRESS_CIDRS for an address or in-cluster destination instead." >&2
            exit 1
          fi
        done < <(k8s_iso_print_list "$ISO_FQDN_HOSTS")
      fi
      case "${HIVE_K8S_READONLY_ROOT:-1}" in
        1|0) ISO_READONLY_ROOT="${HIVE_K8S_READONLY_ROOT:-1}" ;;
        *) echo "ERROR: HIVE_K8S_READONLY_ROOT must be 1 (default) or 0." >&2; exit 1 ;;
      esac
      if [[ -z "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
        echo "NOTE: HIVE_K8S_ISOLATION=hardened without HIVE_K8S_RUNTIME_CLASS: the pod is locked down but" >&2
        echo "      still shares the node's kernel. Set HIVE_K8S_RUNTIME_CLASS (e.g. gvisor, kata-qemu) for a" >&2
        echo "      sandboxed runtime." >&2
      fi
      if [[ -n "$ISO_FQDN_POLICY" ]]; then
        echo "NOTE: HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY}: the pod's external destinations are named" >&2
        echo "      exactly (${ISO_FQDN_HOSTS//,/ }) in a CiliumNetworkPolicy, and the standard NetworkPolicy" >&2
        echo "      carries no address rule. This is enforced only where Cilium is the network plugin;" >&2
        echo "      anywhere else the pod's egress fails closed. Its DNS selector assumes k8s-app=kube-dns." >&2
      elif [[ -z "${HIVE_K8S_EGRESS_CIDRS:-}" ]]; then
        echo "NOTE: HIVE_K8S_EGRESS_CIDRS is unset. A NetworkPolicy cannot name hosts, so the generated policy" >&2
        echo "      allows public addresses on the worker's ports and blocks every private, node and metadata" >&2
        echo "      address. Set HIVE_K8S_EGRESS_CIDRS to the blocks of your hive, GitHub and model endpoint" >&2
        echo "      for an exact list (required when any of them has a private address), or set" >&2
        echo "      HIVE_K8S_EGRESS_FQDN_POLICY=${K8S_ISO_FQDN_POLICY} on a Cilium cluster to name the hosts." >&2
      fi
    fi

    # ── Headless-backend preflight (#2549 / #2660) ──
    # The workload runs headless. Only the backends in HEADLESS_BACKENDS have a
    # verified non-interactive entry point; anything else makes the relay refuse
    # work loudly at startup. Warn to STDERR (never stdout — stdout is the YAML
    # that gets piped to kubectl) so the contributor is told BEFORE they apply,
    # rather than debugging a crash-looping pod. We still emit the manifest so an
    # operator switching AGENT_BACKEND to a supported one need not regenerate.
    BACKEND_HEADLESS_OK=false
    for b in $HEADLESS_BACKENDS; do
      if [[ "$b" == "$BACKEND" ]]; then BACKEND_HEADLESS_OK=true; break; fi
    done
    if [[ "$BACKEND_HEADLESS_OK" != true ]]; then
      echo "WARNING: AGENT_BACKEND='${BACKEND}' has no headless (non-interactive) mode." >&2
      echo "         The headless Deployment supports only: ${HEADLESS_BACKENDS}." >&2
      echo "         This backend would refuse work at startup. Re-run 'just contribute-setup <cli>'" >&2
      echo "         with one of the supported backends before applying." >&2
    fi

    # ── Helper: base64-encode a value (portable across macOS and Linux) ──
    b64() {
      printf '%s' "$1" | base64 | tr -d '\n'
    }

    # ── Backend credential preflight (#5103) ──
    #
    # Before this existed the generated workload carried NO credential for the
    # agent CLI it was told to run: the pod authenticated to the hub
    # (HIVE_REGISTRATION_TOKEN) and to GitHub (GH_TOKEN), then launched a
    # backend with nothing to authenticate WITH — it deployed cleanly, went
    # Ready, accepted a task, and could do no work. All five allow-listed
    # headless backends had the gap.
    #
    # Each backend below either contributes its credential material to the
    # Secret, or the generation REFUSES with a message naming exactly what is
    # missing — a refusal at generation beats a manifest that cannot work.
    # HIVE_K8S_ALLOW_MISSING_BACKEND_CREDENTIALS=1 is the explicit escape hatch
    # for an operator who supplies credentials out of band (their own Secret,
    # an injector, a patched pod); it downgrades every refusal to a stderr
    # warning, mirroring the unsupported-backend warning above.
    #
    # A backend that is not headless-capable at all skips this preflight: the
    # warning above already says the pod cannot work, and failing it again over
    # credentials would bury the real message.
    CRED_YAML=""
    add_cred() { CRED_YAML+="  $1: $2"$'\n'; }
    CRED_MISSING=""
    if [[ "$BACKEND_HEADLESS_OK" == true ]]; then
      case "$BACKEND" in
        cline)
          if CLINE_CONFIG_JSON=$("${HIVE_CLINE_RUNNER:-crux}" cline-turn --model "${AGENT_MODEL:-}" --export-provider-config); then
            add_cred "HIVE_CLINE_PROVIDERS_B64" "$(b64 "$(b64 "$CLINE_CONFIG_JSON")")"
            unset CLINE_CONFIG_JSON
          else
            CRED_MISSING="cline requires a current crux with cline-turn and a configured dedicated API-key provider; run cline auth and set AGENT_MODEL=provider/model."
          fi
          ;;
        claude)
          # Two routes, explicit key first (operator intent beats a file that
          # happens to exist): ANTHROPIC_API_KEY travels as itself and the CLI
          # reads it natively; otherwise the operator's logged-in OAuth
          # credential file travels base64-wrapped in one env var and the
          # container entrypoint materializes it at ~/.claude/.credentials.json
          # (bin/contributor-agent.sh). The pod refreshes tokens against its
          # own ephemeral copy; the laptop's file is never written back.
          if [[ -n "${ANTHROPIC_API_KEY:-}" ]]; then
            add_cred "ANTHROPIC_API_KEY" "$(b64 "${ANTHROPIC_API_KEY}")"
          elif [[ -f "${HOME}/.claude/.credentials.json" ]]; then
            add_cred "HIVE_CLAUDE_CREDENTIALS_B64" "$(b64 "$(base64 < "${HOME}/.claude/.credentials.json" | tr -d '\n')")"
          else
            CRED_MISSING="claude has no credential to ship: set ANTHROPIC_API_KEY in this shell, or log the CLI in once on this machine (run 'claude', then /login) so ~/.claude/.credentials.json exists."
          fi
          ;;
        litellm)
          if [[ -n "${HIVE_LITELLM_ENDPOINT:-}" && -n "${ANTHROPIC_API_KEY:-}${ANTHROPIC_AUTH_TOKEN:-}" ]]; then
            add_cred "HIVE_LITELLM_ENDPOINT" "$(b64 "${HIVE_LITELLM_ENDPOINT}")"
            if [[ -n "${ANTHROPIC_API_KEY:-}" ]]; then
              add_cred "ANTHROPIC_API_KEY" "$(b64 "${ANTHROPIC_API_KEY}")"
            fi
            if [[ -n "${ANTHROPIC_AUTH_TOKEN:-}" ]]; then
              add_cred "ANTHROPIC_AUTH_TOKEN" "$(b64 "${ANTHROPIC_AUTH_TOKEN}")"
            fi
            if [[ -n "${HIVE_LITELLM_API_KEY:-}" ]]; then
              add_cred "HIVE_LITELLM_API_KEY" "$(b64 "${HIVE_LITELLM_API_KEY}")"
            fi
          else
            CRED_MISSING="litellm needs HIVE_LITELLM_ENDPOINT and an ANTHROPIC_API_KEY (or an ANTHROPIC_AUTH_TOKEN, for a server that takes a bearer token) for inference set in this shell when generating."
          fi
          ;;
        goose)
          # The entrypoint writes ~/.config/goose/config.yaml from
          # GOOSE_PROVIDER/GOOSE_MODEL if absent; goose reads GOOSE_API_KEY
          # from the environment. A hosted provider without its key cannot
          # work, so the key is required alongside the provider; the local
          # ollama default that works on a laptop does not exist in a pod.
          if [[ -n "${GOOSE_PROVIDER:-}" && -n "${GOOSE_API_KEY:-}" ]]; then
            add_cred "GOOSE_PROVIDER" "$(b64 "${GOOSE_PROVIDER}")"
            add_cred "GOOSE_API_KEY" "$(b64 "${GOOSE_API_KEY}")"
            if [[ -n "${GOOSE_MODEL:-}" ]]; then add_cred "GOOSE_MODEL" "$(b64 "${GOOSE_MODEL}")"; fi
          else
            CRED_MISSING="goose needs GOOSE_PROVIDER and GOOSE_API_KEY set in this shell when generating (GOOSE_MODEL optional)."
          fi
          ;;
        copilot|codex)
          # Both authenticate through OAuth state directories (~/.copilot,
          # ~/.codex) whose refresh/rewrite behavior inside an unattended pod
          # is UNVERIFIED — shipping a mechanism that may sign the pod out
          # mid-task would recreate this bug with extra steps. Refuse honestly
          # and point at the paths that are verified. Plumbing these is
          # tracked in kubestellar/hive#5103.
          CRED_MISSING="${BACKEND} authenticates via an OAuth state directory whose behavior in an unattended pod is unverified (kubestellar/hive#5103); use 'just contribute-hive ${BACKEND}' (container) or a claude/litellm/goose pod instead."
          ;;
      esac
    fi
    if [[ -n "$CRED_MISSING" ]]; then
      if [[ "${HIVE_K8S_ALLOW_MISSING_BACKEND_CREDENTIALS:-}" == "1" ]]; then
        echo "WARNING: emitting a workload with NO ${BACKEND} credential (escape hatch set)." >&2
        echo "         ${CRED_MISSING}" >&2
        echo "         The pod will deploy, go Ready, accept a task, and be unable to run it" >&2
        echo "         unless you provide the credential out of band." >&2
      else
        echo "ERROR: ${CRED_MISSING}" >&2
        echo "       Refusing to emit a workload whose agent CLI cannot authenticate" >&2
        echo "       (kubestellar/hive#5103). Set HIVE_K8S_ALLOW_MISSING_BACKEND_CREDENTIALS=1" >&2
        echo "       to emit anyway if you provide the credential out of band." >&2
        exit 1
      fi
    fi

    # ── Build the YAML ──
    REG_TOKEN_B64=$(b64 "${HIVE_REGISTRATION_TOKEN:-}")
    GH_TOKEN_B64=$(b64 "${GH_TOKEN:-}")

    YAML=""
    YAML+="---"$'\n'
    YAML+="apiVersion: v1"$'\n'
    YAML+="kind: Namespace"$'\n'
    YAML+="metadata:"$'\n'
    YAML+="  name: ${NS}"$'\n'
    YAML+="---"$'\n'
    YAML+="# Non-sensitive contributor configuration"$'\n'
    YAML+="apiVersion: v1"$'\n'
    YAML+="kind: ConfigMap"$'\n'
    YAML+="metadata:"$'\n'
    YAML+="  name: ${CONFIGMAP_NAME}"$'\n'
    YAML+="  namespace: ${NS}"$'\n'
    YAML+="  labels:"$'\n'
    YAML+="    app.kubernetes.io/name: hive-contributor"$'\n'
    YAML+="    app.kubernetes.io/component: config"$'\n'
    YAML+="data:"$'\n'
    YAML+="  HIVE_HUB: \"${HIVE_HUB:-}\""$'\n'
    YAML+="  CONTRIBUTOR_ID: \"${CONTRIBUTOR_ID:-}\""$'\n'
    YAML+="  CONTRIBUTOR_USERNAME: \"${CONTRIBUTOR_USERNAME:-}\""$'\n'
    YAML+="  AGENT_BACKEND: \"${BACKEND}\""$'\n'
    # JSON-quoted strings keep model names and effort values from altering YAML.
    if [[ -n "$AGENT_MODEL" ]]; then
      YAML+="  AGENT_MODEL: $(jq -n --arg value "$AGENT_MODEL" '$value')"$'\n'
    fi
    if [[ -n "$AGENT_REASONING_EFFORT" ]]; then
      YAML+="  AGENT_REASONING_EFFORT: $(jq -n --arg value "$AGENT_REASONING_EFFORT" '$value')"$'\n'
    fi
    # A pod has no TTY, so the relay MUST run headless (#2660/#2549); the
    # interactive tmux path would stall forever. Carried in the ConfigMap so the
    # Deployment picks it up via envFrom with everything else.
    YAML+="  CONTRIBUTOR_MODE: \"${MODE_HEADLESS}\""$'\n'
    # Path the headless relay writes its lifecycle state to; the Deployment's
    # liveness/readiness probes read this same file.
    YAML+="  HIVE_HEADLESS_STATUS_FILE: \"${HEADLESS_STATUS_FILE}\""$'\n'
    YAML+="---"$'\n'
    YAML+="# Sensitive credentials — treat as secret"$'\n'
    YAML+="apiVersion: v1"$'\n'
    YAML+="kind: Secret"$'\n'
    YAML+="metadata:"$'\n'
    YAML+="  name: ${SECRET_NAME}"$'\n'
    YAML+="  namespace: ${NS}"$'\n'
    YAML+="  labels:"$'\n'
    YAML+="    app.kubernetes.io/name: hive-contributor"$'\n'
    YAML+="    app.kubernetes.io/component: secrets"$'\n'
    YAML+="type: Opaque"$'\n'
    YAML+="data:"$'\n'
    YAML+="  HIVE_REGISTRATION_TOKEN: ${REG_TOKEN_B64}"$'\n'
    YAML+="  GH_TOKEN: ${GH_TOKEN_B64}"$'\n'
    # Backend credential material from the preflight above (#5103): the agent
    # CLI's own credential, delivered the same way as GH_TOKEN and covered by
    # the same interim credential note on the Deployment below.
    YAML+="${CRED_YAML}"

    # ── Probe command (#2660 status file) ──
    # The kubelet execs this against the pod. It reads the coarse lifecycle state
    # the headless relay writes (waiting/working/done/failed):
    #   file missing            -> exit 1  (relay not up yet / died before writing)
    #   state == "failed"       -> exit 1  (task wedged & killed by the relay's
    #                                        HEADLESS_TASK_TIMEOUT_MS, or a spawn
    #                                        error — surface as unhealthy, NOT a
    #                                        healthy-looking-but-stalled pod)
    #   waiting|working|done    -> exit 0  (alive and connected)
    # Emitted as a YAML block sequence (one arg per line) and written with a
    # block scalar so shell quoting inside the command can't corrupt the YAML.
    # We grep for the "state" line then test its VALUE — the relay only ever
    # writes one of the four known values, so a plain grep on the file is enough
    # and avoids needing jq. `grep -q failed` on the state line is the fail case;
    # a matching known-good state is the pass case; anything else (no file, no
    # recognised state) fails closed.
    PROBE_STEP1='STATE=$(sed -n "s/.*\"state\"[^\"]*\"\\([a-z]*\\)\".*/\\1/p" '"${HEADLESS_STATUS_FILE}"' 2>/dev/null | head -1)'
    PROBE_STEP2='case "$STATE" in waiting|working|done) exit 0 ;; *) exit 1 ;; esac'

    # ── Deployment: the workload that actually runs the contributor (#2549) ──
    YAML+="---"$'\n'
    YAML+="# The contributor workload. Runs the relay HEADLESS (#2660): no TTY, one"$'\n'
    YAML+="# one-shot CLI invocation per task. A long-lived Deployment (not a Job)"$'\n'
    YAML+="# because the relay stays connected to the hub and pulls work over time;"$'\n'
    YAML+="# Kubernetes restarts it on failure and keeps a stable identity — the"$'\n'
    YAML+="# exact reason an operator wants a cluster over a laptop."$'\n'
    YAML+="#"$'\n'
    YAML+="# INTERIM CREDENTIAL NOTE (#2537, #5103): the Secret above carries a"$'\n'
    YAML+="# long-lived, personal GH_TOKEN (scope repo,read:org) and, when the"$'\n'
    YAML+="# selected backend requires one, that backend's own credential (an API"$'\n'
    YAML+="# key, or a Claude OAuth credential file with a refresh token)."$'\n'
    YAML+="# In a cluster these are base64 (NOT"$'\n'
    YAML+="# encrypted), readable by anyone with 'get secrets' in this namespace and"$'\n'
    YAML+="# by cluster-scoped operators/backups. This is materially more exposed"$'\n'
    YAML+="# than a 0600 file on a laptop. Revoke any time with: gh auth logout (or"$'\n'
    YAML+="# revoke the token in GitHub settings). Gating the credential on explicit"$'\n'
    YAML+="# task acceptance is tracked in kubestellar/hive#2537 and is NOT solved"$'\n'
    YAML+="# here — this path reuses the existing Secret rather than inventing new"$'\n'
    YAML+="# long-lived credential plumbing."$'\n'
    YAML+="apiVersion: apps/v1"$'\n'
    YAML+="kind: Deployment"$'\n'
    YAML+="metadata:"$'\n'
    YAML+="  name: ${DEPLOYMENT_NAME}"$'\n'
    YAML+="  namespace: ${NS}"$'\n'
    YAML+="  labels:"$'\n'
    YAML+="    app.kubernetes.io/name: hive-contributor"$'\n'
    YAML+="    app.kubernetes.io/component: relay"$'\n'
    YAML+="spec:"$'\n'
    # Single replica: one relay per registration token / contributor identity.
    # Scaling capacity means more (separately-registered) contributors, not more
    # replicas of the same token — so a fixed 1 here, documented.
    YAML+="  replicas: 1"$'\n'
    YAML+="  selector:"$'\n'
    YAML+="    matchLabels:"$'\n'
    YAML+="      app.kubernetes.io/name: hive-contributor"$'\n'
    YAML+="      app.kubernetes.io/component: relay"$'\n'
    YAML+="  template:"$'\n'
    YAML+="    metadata:"$'\n'
    YAML+="      labels:"$'\n'
    YAML+="        app.kubernetes.io/name: hive-contributor"$'\n'
    YAML+="        app.kubernetes.io/component: relay"$'\n'
    YAML+="    spec:"$'\n'
    # Deployment pods are always restartPolicy: Always (the API rejects anything
    # else) — the relay is meant to run forever and reconnect, so this is the
    # right shape. Stated for the reader; not settable here.
    YAML+="      restartPolicy: Always"$'\n'
    # Optional sandbox runtime (e.g. gvisor, kata-qemu); omitted entirely when unset
    # so the default manifest is unchanged. The RuntimeClass must already exist.
    if [[ -n "${HIVE_K8S_RUNTIME_CLASS:-}" ]]; then
      YAML+="      runtimeClassName: ${HIVE_K8S_RUNTIME_CLASS}"$'\n'
    fi
    if [[ "$ISOLATION" == "hardened" ]]; then
      YAML+="$(k8s_iso_pod_security "      " "${HIVE_K8S_SERVICE_ACCOUNT:-}")"$'\n'
      if [[ "$ISO_READONLY_ROOT" == "1" ]]; then
        YAML+="      volumes:"$'\n'
        YAML+="$(k8s_iso_volume_items "        ")"$'\n'
      fi
    fi
    YAML+="      containers:"$'\n'
    YAML+="        - name: contributor"$'\n'
    YAML+="          image: ${IMAGE}"$'\n'
    # Pull the pinned tag on restart so a moved tag can't silently swap the code
    # under a running contributor; a digest/pinned tag is recommended for repro.
    YAML+="          imagePullPolicy: Always"$'\n'
    # envFrom pulls the whole ConfigMap (incl. CONTRIBUTOR_MODE=headless) and the
    # whole Secret — no per-key wiring to drift out of sync with the generator.
    YAML+="          envFrom:"$'\n'
    YAML+="            - configMapRef:"$'\n'
    YAML+="                name: ${CONFIGMAP_NAME}"$'\n'
    YAML+="            - secretRef:"$'\n'
    YAML+="                name: ${SECRET_NAME}"$'\n'
    YAML+="          resources:"$'\n'
    YAML+="            requests:"$'\n'
    YAML+="              memory: \"${MEM_REQUEST}\""$'\n'
    YAML+="              cpu: \"${CPU_REQUEST}\""$'\n'
    YAML+="            limits:"$'\n'
    YAML+="              memory: \"${MEM_LIMIT}\""$'\n'
    YAML+="              cpu: \"${CPU_LIMIT}\""$'\n'
    if [[ "$ISOLATION" == "hardened" ]]; then
      YAML+="$(k8s_iso_container_security "          " "$ISO_READONLY_ROOT")"$'\n'
      if [[ "$ISO_READONLY_ROOT" == "1" ]]; then
        YAML+="$(k8s_iso_volume_mounts "          ")"$'\n'
      fi
    fi
    # Readiness: gates the pod Ready only once the relay has authenticated and
    # written a non-failed state. A wedged/failed relay drops out of Ready.
    # emit_probe <indent> — appends an exec: command block sequence with the two
    # probe steps as a single `sh -c` argument, block-scalar formatted so quoting
    # inside the script can't corrupt the surrounding YAML.
    emit_probe() {
      local ind="$1"
      YAML+="${ind}exec:"$'\n'
      YAML+="${ind}  command:"$'\n'
      YAML+="${ind}    - sh"$'\n'
      YAML+="${ind}    - -c"$'\n'
      YAML+="${ind}    - |"$'\n'
      YAML+="${ind}      ${PROBE_STEP1}"$'\n'
      YAML+="${ind}      ${PROBE_STEP2}"$'\n'
    }

    YAML+="          readinessProbe:"$'\n'
    emit_probe "            "
    YAML+="            initialDelaySeconds: 15"$'\n'
    YAML+="            periodSeconds: 15"$'\n'
    YAML+="            failureThreshold: 3"$'\n'
    # Liveness: restarts the pod if the relay reports failed (a CLI killed by the
    # HEADLESS_TASK_TIMEOUT_MS watchdog) or stops writing the file entirely.
    # Longer initialDelay so a slow first authenticate isn't mistaken for death.
    YAML+="          livenessProbe:"$'\n'
    emit_probe "            "
    YAML+="            initialDelaySeconds: 60"$'\n'
    YAML+="            periodSeconds: 30"$'\n'
    YAML+="            failureThreshold: 3"

    # ── NetworkPolicy (isolation option only) ──
    # Default deny in both directions for the contributor pod. Egress is
    # cluster DNS plus the ports of the hive, GitHub and the model endpoint —
    # as an address rule, or, when HIVE_K8S_EGRESS_FQDN_POLICY names them, as
    # a Cilium host-name policy and no address rule at all.
    if [[ "$ISOLATION" == "hardened" ]]; then
      ISO_PORTS=()
      while IFS= read -r p; do ISO_PORTS+=("$p"); done < <(k8s_iso_ports "${HIVE_HUB:-}" "${HIVE_LITELLM_ENDPOINT:-}" "${ANTHROPIC_BASE_URL:-}")
      YAML+=$'\n'"---"$'\n'
      YAML+="# Default-deny NetworkPolicy for the contributor pod (HIVE_K8S_ISOLATION=hardened)."$'\n'
      YAML+="# No inbound connections. Outbound: cluster DNS, and the hive, GitHub and the"$'\n'
      YAML+="# model endpoint on their ports. It takes effect only where the cluster's"$'\n'
      YAML+="# network plugin enforces NetworkPolicy."$'\n'
      YAML+="apiVersion: networking.k8s.io/v1"$'\n'
      YAML+="kind: NetworkPolicy"$'\n'
      YAML+="metadata:"$'\n'
      YAML+="  name: ${DEPLOYMENT_NAME}-isolation"$'\n'
      YAML+="  namespace: ${NS}"$'\n'
      YAML+="  labels:"$'\n'
      YAML+="    app.kubernetes.io/name: hive-contributor"$'\n'
      YAML+="    app.kubernetes.io/component: isolation"$'\n'
      YAML+="spec:"$'\n'
      YAML+="  podSelector:"$'\n'
      YAML+="    matchLabels:"$'\n'
      YAML+="      app.kubernetes.io/name: hive-contributor"$'\n'
      YAML+="      app.kubernetes.io/component: relay"$'\n'
      YAML+="  policyTypes:"$'\n'
      YAML+="    - Ingress"$'\n'
      YAML+="    - Egress"$'\n'
      YAML+="  ingress: []"$'\n'
      YAML+="  egress:"$'\n'
      YAML+="$(k8s_iso_dns_rule "    " "$ISO_DNS_NS")"$'\n'
      if [[ -n "$ISO_FQDN_POLICY" ]]; then
        # The host-name policy below carries the destinations; the standard
        # policy keeps DNS and carries no address rule, so nothing broader
        # than the named hosts is allowed anywhere.
        ISO_FQDN_PORTS="$(printf '%s,' "${ISO_PORTS[@]}")"
        YAML+="$(k8s_iso_cilium_policy "" "$NS" "${DEPLOYMENT_NAME}-isolation-fqdn" "hive-contributor" "relay" "$ISO_DNS_NS" "$ISO_FQDN_HOSTS" "${ISO_FQDN_PORTS%,}")"
      else
        YAML+="$(k8s_iso_external_rule "    " "${HIVE_K8S_EGRESS_CIDRS:-}" "${ISO_PORTS[@]}")"
      fi
    fi

    # ── Output ──
    OUTFILE="{{outfile}}"
    if [[ -n "$OUTFILE" ]]; then
      echo "$YAML" > "$OUTFILE"
      echo "✓ K8s contributor workload written to ${OUTFILE}"
      echo "  Namespace + ConfigMap + Secret + Deployment (headless relay, image ${IMAGE})"
      echo ""
      echo "Apply with:"
      echo "  kubectl apply -f ${OUTFILE}"
      echo ""
      echo "Then watch it come up:"
      echo "  kubectl -n ${NS} rollout status deploy/${DEPLOYMENT_NAME}"
      echo ""
      echo "Interim credential note (#2537): the Secret holds a long-lived personal"
      echo "GH_TOKEN — base64, not encrypted, and cluster-readable. Revoke any time"
      echo "with 'gh auth logout'. Pin the image with a 3rd arg, e.g.:"
      echo "  just contribute-k8s ${NS} ${OUTFILE} <git-short-sha>"
    else
      echo "$YAML"
      echo ""
      echo "# Apply with: just contribute-k8s {{namespace}} | kubectl apply -f -"
      echo "# Or save:    just contribute-k8s {{namespace}} manifests.yaml"
      echo "# Then:       kubectl -n {{namespace}} rollout status deploy/${DEPLOYMENT_NAME}"
      echo "# Pin image:  just contribute-k8s {{namespace}} manifests.yaml <git-short-sha>"
      echo "# Interim credential note (#2537): Secret holds a long-lived personal GH_TOKEN"
      echo "#   (base64, cluster-readable). Revoke with 'gh auth logout'."
    fi
