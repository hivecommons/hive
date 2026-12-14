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

## Phase 2 candidates (verification required before any claim)

| Tool | Known shape | Missing evidence |
|---|---|---|
| Factory Droid | droid exec is non-interactive; -m/--model and --auto low/medium/high exist (verified against @factory/cli 1.33.0 --help) | --skip-permissions-unsafe must never be wired; default autonomy in exec mode and browser-login credential story need capture |
| Cursor Agent | upstream headless print mode exists | binary install contract, auth, permission flags |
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
