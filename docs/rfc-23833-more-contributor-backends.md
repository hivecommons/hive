# RFC #23833: More contributor CLI backends (headless-first)

Status: proposal, slice 1 implemented alongside this document (qwen, crush). Maintainer decisions requested below are open; nothing here changes assignment, trust, or tier enforcement beyond the new backends' own entries.

Scope: contributor relay backends only. Hub-agent launch paths, model capability tiers (RFC #6825), and provider placement (RFC #5698) are separate documents and are not changed.

## Context

Contributors reach Hive through coding-agent CLIs ("backends"). KNOWN_BACKENDS in config/backends.conf lists the shell-known CLIs. A widely used router's CLI-tools page (9Router v0.6.2) lists the tools contributors try to bring. Several are already Hive backends: Claude Code, Codex, Copilot, OpenCode, Kilo Code, Cline, Pi, Oh My Pi (omp), and Antigravity (agy). The rest split into three groups: verifiable headless CLIs, GUI-only tools with no headless task shape, and names with no upstream binary evidence yet.

## Proposal

Add backends headless-first at the tier the evidence supports, under the acceptance bar in src/docs/backend-support-tiers.md: list parity, declared local posture, flag-honoring proof, honest credential detection, documentation rows, changelog fragment, and for T3 a per-backend refusal gate. Headless-only backends (opencode, kilo, muse precedent) get a HEADLESS_BACKENDS entry only after the one-shot argv is verified against the installed binary, and get no interactive tmux wiring.

## Slice 1: qwen and crush (this change)

| Tool | Binary | Install | Headless invocation | Model flag | Unattended flag | Tier |
|---|---|---|---|---|---|---|
| Qwen Code | qwen | npm @qwen-code/qwen-code 0.30.0, host-installed | positional prompt is one-shot by default in 0.30.0 | -m/--model | --approval-mode yolo | T3, headless-only, host |
| Crush | crush | charmbracelet/crush v1.0.0 release binary, host-installed | crush run with prompt positional | run -m/--model provider/model | run -y | T3, headless-only, host |

Evidence gathered against the installed binaries:

- qwen --approval-mode bogus exits 1 and lists the accepted choices (plan, default, auto-edit, auto, yolo).
- qwen --sandbox bogus prints "Invalid sandbox command" and still exits 0. Per criterion 3 that flag is not a control, so hive does not wire it and claims no sandbox. T2 promotion needs a sandbox value the binary rejects when invalid, or a container boundary.
- qwen with no credential selected fails its first one-shot run ("No auth type is selected"). detect_cli therefore probes OPENAI_API_KEY, DASHSCOPE_API_KEY, QWEN_API_KEY, or a non-empty ~/.qwen/settings.json. An OpenAI-compatible gateway works through --openai-base-url and --openai-api-key.
- crush --yolo=banana is rejected with an ERROR line and a non-zero exit, proving the flag is parsed, not ignored.
- crush run -y with no provider configured fails with "No providers configured". detect_cli probes ~/.config/crush/crush.json or an ambient provider key (ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY).
- crush -y blocks dangerous commands by vendor deny patterns. Those patterns are not inspected or tested by hive, so crush is refusal-gated T3, not T2 denylisted. -yy (sysadmin mode) is never wired.

Neither binary is added to the contributor image in this slice (agy precedent: headless-capable on host, out of the image, out of K8S_HEADLESS_BACKENDS). Container mode refuses up front in the Justfile; local mode refuses without the per-backend HIVE_QWEN_DANGEROUSLY_RUN_UNCONFINED=1 or HIVE_CRUSH_DANGEROUSLY_RUN_UNCONFINED=1 opt-in.

## Slice 2: droid, codewhale, kiro, grok, hermes

Verified against installed binaries in a dev container (parse and auth-gate level; no valid credentials were available for any tool, so no end-to-end task run is claimed for any backend in this slice or slice 1):

- Factory Droid 1.33.0: `droid exec` owns `--model` and `--auto`; an invalid `--auto` value exits 1 listing low, medium, high. `--skip-permissions-unsafe` is mutually exclusive with `--auto` and is never wired. No-credential exec fails fast naming `FACTORY_API_KEY`.
- CodeWhale 0.10.5 (formerly deepseek-tui, which is why both names appear in router lists): `codewhale exec` owns `--model`/`--auto`; invalid `--permission-mode` and `--auto=bogus` values exit 2. No-credential exec fails at provider preflight naming `DEEPSEEK_API_KEY` for the default provider.
- Kiro CLI 3.10.2: `kiro-cli chat --no-interactive` with the engine pinned to v3 in the relay spec tokens (selection is stateful). `--trust-all-tools` rejects invalid boolean values with exit 2; the free-form `--trust-tools` pattern list accepted a bogus value at parse time and is not wired. Probe is `KIRO_API_KEY` or `kiro-cli whoami` (settings and data files are created logged out, so file presence proves nothing).
- Grok Build 1.0.112: `grok -p` single-turn mode; `--permission-mode bypassPermissions` rejects invalid modes with exit 2 listing the accepted values (`--always-approve`/`--yolo` are aliases). Probe is `XAI_API_KEY` or `~/.grok/auth.json`; `grok models` exits 0 unauthenticated and is not a probe. Org policy can refuse headless runs regardless of local flags (documented in the shipped user guide).
- Cursor rename: Cursor folded into Grok Build on 2026-11-30 (official announcement, grok.com/news/cursor-is-now-grok-build). The new Grok Build CLI (the `grok` binary) keeps the Grok interface and runs Cursor's agent harness; the legacy `cursor-agent` Node CLI still installs (2026.12.10-bbb5732, print mode `-p`) but is the same product's previous generation, so hive registers one backend for it (grok) instead of two. A cursor backend verified during this slice was removed before merge for exactly this reason.

Amp was verified and deferred: its unattended flag `--dangerously-allow-all` is hidden from `--help`, the documented settings equivalent is deprecated past its removal date, and a no-credential `-x` run hangs in a device-login flow instead of failing fast. It needs a documented unattended flag before it meets the flag-honoring bar.
Hermes Agent 0.19.0 was verified in the same pass and included: `hermes -z` is the one-shot mode (approvals auto-bypassed by design), `--yolo` is the explicit unattended flag and rejects invalid values with exit 2, `-m/--model` is top-level, and a no-credential `-z` run fails fast naming the missing provider configuration. Probe is a provider env key or `~/.hermes/.env` / `auth.json` (`hermes --version` exits 0 with nothing configured).

OpenClaw was verified and deferred: `openclaw agent exec` is a genuine isolated headless turn, but there is no per-run permission flag — unattended posture requires mutating persistent user config via `openclaw exec-policy preset`, which is not a Hive-style per-invocation gated flag. It also needs stdin from /dev/null and slow-startup timeout headroom. Revisit once the per-run `--config-override` policy overlay is verified end to end.

## Phase 2 candidates (verification required before any claim)

| Tool | Known shape | Missing evidence |
|---|---|---|
| Factory Droid | droid exec is non-interactive; -m/--model and --auto low/medium/high exist (verified against @factory/cli 1.33.0 --help) | --skip-permissions-unsafe must never be wired; default autonomy in exec mode and browser-login credential story need capture |
| Cursor Agent | renamed Grok Build on 2026-11-30; covered by the grok backend above | legacy cursor-agent Node CLI not registered separately |
| Amp | execute mode reported upstream | verify binary, flags, auth headlessly |
| Hermes Agent | single-shot mode reported upstream | verify flag name, install, credential probe |
| OpenClaw | gateway-shaped agent | headless task contract (argv, exit codes) |
| Kiro CLI | chat non-interactive mode reported | AWS SSO credential story for unattended runs |
| DeepSeek TUI, Grok Build | mentioned by routers | binary name, headless mode, auth |

## Out of scope as backends

No headless CLI task shape: Claude Cowork, Roo Code, Continue, Devin, OpenDesign, Cursor desktop. Antigravity IDE and Kiro IDE are reached by 9Router through MITM interception, not by a CLI hive can launch; agy already covers Antigravity CLI. Names with no upstream binary evidence yet (jcode, ForgeCode, Smelt, CodeWhale) need a binary and docs link before discussion.

## Decisions requested

1. Host-installed binary for T3 headless-only backends (agy precedent) versus requiring a pinned, checksummed image install in the same PR.
2. Qwen sandbox promotion bar: accept T3 until --sandbox rejects invalid values, or wire the container boundary first.
3. Crush -y: keep T3 refusal-gated until the vendor deny patterns are inspected and tested, or audit them now for a T2 denylist claim.

## Acceptance (slice 1)

Shell and Go backend lists agree; every new backend declares a local posture; unconfined backends refuse local launch without their own opt-in; relay headless argv tests build the exact one-shot invocations; the PR body carries tier claims per path plus flag transcripts. Non-goals: model capability claims, image installs, interactive pane support for headless-only backends, assignment or trust changes.
