# RFC #23833: More contributor CLI backends (headless-first)

Status: slices 1 (qwen, crush; #23836) and 2 (droid, codewhale, kiro, grok, hermes; #23841) are merged on v6, and slice 3 (openclaw; #24794) registers OpenClaw as a T3 headless-only backend (see Slice 3). All three maintainer decisions are resolved (see Decisions). Amp and OpenClaw were re-verified on 2026-12-17; Amp remains deferred (see Remaining candidates). A third Amp pass found that neither of its gates holds yet: the only validated posture route uses permission rules that Amp itself announces as removed, and the relay startup deadline does not bound its bad-credential hang (#24795). Nothing here changes assignment, trust, or tier enforcement beyond the new backends' own entries.

Scope: contributor relay backends only. Hub-agent launch paths, model capability tiers (RFC #6825), and provider placement (RFC #5698) are separate documents and are not changed.

## Context

Contributors reach Hive through coding-agent CLIs ("backends"). KNOWN_BACKENDS in config/backends.conf lists the shell-known CLIs. A widely used router's CLI-tools page (9Router v0.6.2) lists the tools contributors try to bring. Several are already Hive backends: Claude Code, Codex, Copilot, OpenCode, Kilo Code, Cline, Pi, Oh My Pi (omp), and Antigravity (agy). The rest split into three groups: verifiable headless CLIs, GUI-only tools with no headless task shape, and names with no upstream binary evidence yet.

## Proposal

Add backends headless-first at the tier the evidence supports, under the acceptance bar in src/docs/backend-support-tiers.md: list parity, declared local posture, flag-honoring proof, honest credential detection, documentation rows, changelog fragment, and for T3 a per-backend refusal gate. Headless-only backends (opencode, kilo, muse precedent) get a HEADLESS_BACKENDS entry only after the one-shot argv is verified against the installed binary, and get no interactive tmux wiring.

## Slice 1: qwen and crush (#23836, merged)

| Tool | Binary | Install | Headless invocation | Model flag | Unattended flag | Tier |
|---|---|---|---|---|---|---|
| Qwen Code | qwen | npm @qwen-code/qwen-code 0.30.0, host-installed | positional prompt is one-shot by default in 0.30.0 | -m/--model | --approval-mode yolo | T3, headless-only, host |
| Crush | crush | charmbracelet/crush v1.0.0 release binary, host-installed | crush run with prompt positional | run -m/--model provider/model | run -y | T3, headless-only, host |

Evidence gathered against the installed binaries:

- qwen --approval-mode bogus exits 1 and lists the accepted choices (plan, default, auto-edit, auto, yolo).
- qwen --sandbox bogus prints "Invalid sandbox command" and still exits 0. Per criterion 3 that flag is not a control, so hive does not wire it and claims no sandbox. T2 promotion waits for an upstream release that rejects an invalid --sandbox value with a non-zero exit (decision 2).
- qwen with no credential selected fails its first one-shot run ("No auth type is selected"). detect_cli therefore probes OPENAI_API_KEY, DASHSCOPE_API_KEY, QWEN_API_KEY, or a non-empty ~/.qwen/settings.json. An OpenAI-compatible gateway works through --openai-base-url and --openai-api-key.
- crush --yolo=banana is rejected with an ERROR line and a non-zero exit, proving the flag is parsed, not ignored.
- crush run -y with no provider configured fails with "No providers configured". detect_cli probes ~/.config/crush/crush.json or an ambient provider key (ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY).
- crush -y blocks dangerous commands by vendor deny patterns. Those patterns are not inspected or tested by hive, so crush is refusal-gated T3, not T2 denylisted. -yy (sysadmin mode) is never wired. Decision 3 keeps it that way (#24797).

Neither binary is added to the contributor image in this slice (agy precedent: headless-capable on host, out of the image, out of K8S_HEADLESS_BACKENDS). Container mode refuses up front in the Justfile; local mode refuses without the per-backend HIVE_QWEN_DANGEROUSLY_RUN_UNCONFINED=1 or HIVE_CRUSH_DANGEROUSLY_RUN_UNCONFINED=1 opt-in.

## Slice 2: droid, codewhale, kiro, grok, hermes (#23841, merged)

Verified against installed binaries in a dev container (parse and auth-gate level; no valid credentials were available for any tool, so no end-to-end task run is claimed for any backend in this slice or slice 1):

- Factory Droid 1.33.0: `droid exec` owns `--model` and `--auto`; an invalid `--auto` value exits 1 listing low, medium, high. `--skip-permissions-unsafe` is mutually exclusive with `--auto` and is never wired. No-credential exec fails fast naming `FACTORY_API_KEY`.
- CodeWhale 0.10.5 (formerly deepseek-tui, which is why both names appear in router lists): `codewhale exec` owns `--model`/`--auto`; invalid `--permission-mode` and `--auto=bogus` values exit 2. No-credential exec fails at provider preflight naming `DEEPSEEK_API_KEY` for the default provider.
- Kiro CLI 3.10.2: `kiro-cli chat --no-interactive` with the engine pinned to v3 in the relay spec tokens (selection is stateful). `--trust-all-tools` rejects invalid boolean values with exit 2; the free-form `--trust-tools` pattern list accepted a bogus value at parse time and is not wired. Probe is `KIRO_API_KEY` or `kiro-cli whoami` (settings and data files are created logged out, so file presence proves nothing).
- Grok Build 1.0.112: `grok -p` single-turn mode; `--permission-mode bypassPermissions` rejects invalid modes with exit 2 listing the accepted values (`--always-approve`/`--yolo` are aliases). Probe is `XAI_API_KEY` or `~/.grok/auth.json`; `grok models` exits 0 unauthenticated and is not a probe. Org policy can refuse headless runs regardless of local flags (documented in the shipped user guide).
- Cursor rename: Cursor folded into Grok Build on 2026-11-30 (official announcement, grok.com/news/cursor-is-now-grok-build). The new Grok Build CLI (the `grok` binary) keeps the Grok interface and runs Cursor's agent harness; the legacy `cursor-agent` Node CLI still installs (2026.12.10-bbb5732, print mode `-p`) but is the same product's previous generation, so hive registers one backend for it (grok) instead of two. A cursor backend verified during this slice was removed before merge for exactly this reason.

Amp was verified and deferred: its unattended flag `--dangerously-allow-all` is hidden from `--help`, the documented settings equivalent is deprecated past its removal date, and a no-credential `-x` run hangs in a device-login flow instead of failing fast. It needs a documented unattended flag before it meets the flag-honoring bar.
Hermes Agent 0.19.0 was verified in the same pass and included: `hermes -z` is the one-shot mode (approvals auto-bypassed by design), `--yolo` is the explicit unattended flag and rejects invalid values with exit 2, `-m/--model` is top-level, and a no-credential `-z` run fails fast naming the missing provider configuration. Probe is a provider env key or `~/.hermes/.env` / `auth.json` (`hermes --version` exits 0 with nothing configured).

OpenClaw was verified and deferred: `openclaw agent exec` is a genuine isolated headless turn, but there is no per-run permission flag — unattended posture requires mutating persistent user config via `openclaw exec-policy preset`, which is not a Hive-style per-invocation gated flag. It also needs stdin from /dev/null and slow-startup timeout headroom. Revisit once the per-run `--config-override` policy overlay is verified end to end. (It was, on 2026-12-17 below, and openclaw is registered in slice 3.)

## Remaining candidates

Every phase-2 candidate from the original table is now either registered or deferred with evidence:

| Tool | Outcome |
|---|---|
| Factory Droid | registered as `droid` (slice 2) |
| Cursor Agent | covered by `grok` after the Cursor to Grok Build rename (slice 2) |
| Hermes Agent | registered as `hermes` (slice 2) |
| Kiro CLI | registered as `kiro` (slice 2) |
| DeepSeek TUI | registered as `codewhale`, its new name (slice 2) |
| Grok Build | registered as `grok` (slice 2) |
| Amp | deferred, re-verified 2026-12-17 (below) |
| OpenClaw | registered as `openclaw` (slice 3, #24794) |

### Amp re-verification (2026-12-17)

Checked against `@ampcode/cli` 0.0.1797465653-g86823f. The npm package `@sourcegraph/amp` is now a stub that tells the user to install `@ampcode/cli`, and `@ampcode/cli` downloads a native binary in its postinstall step.

- `-x/--execute` is documented as execute mode: it takes the prompt as an argument or on stdin.
- The unattended flag `--dangerously-allow-all` is still absent from `--help`. The CLI does parse it: `--dangerously-allow-all=banana` exits 1 with `unknown option`. Unknown flags such as `--totally-bogus` are also rejected with exit 1.
- Without credentials, `-x` now fails on its own: it tries a login flow, prints `Login failed: The operation timed out.` and exits 1 after about 10 s. The hang recorded in slice 2 no longer happens in this case.
- With a bogus `AMP_API_KEY`, `-x` still produced nothing after 30 s, when the outer timeout killed it.
- Tool permissions are now set by rules (`amp permissions`), and a run can be given its own settings with `--settings-file`. The second pass below tests this route.

Amp stays deferred. It needs two things before a slice: a documented unattended flag, or a verified `--settings-file` permission-rule posture, and a run with a bad credential that fails within a bounded time.

#### Second pass, same day (#24795)

Checked against `@ampcode/cli` 0.0.1797494452-g419e3d (released 2026-12-17T08:00Z) with a fresh `HOME`.

- `--dangerously-allow-all` is still absent from `--help`. The help's settings reference now documents `amp.dangerouslyAllowAll`, but the setting is not validated: a settings file with `"amp.dangerouslyAllowAll": "banana"` is accepted without error, so that setting does not pass the flag-honoring bar.
- Permission rules given per run with `--settings-file` are validated. With `{"amp.permissions":[{"tool":"Bash","action":"banana"}]}`, `amp --settings-file FILE permissions test Bash` exits 1 with `Invalid permissions configuration ... expected one of "allow"|"reject"|"ask"|"delegate"`. With `{"amp.permissions":[{"tool":"*","action":"allow"}]}` the same command exits 0 and reports `action: allow`, `source: user`; without the file the built-in rule answers `ask`. **Condition 1 is met** by a per-run settings file with an allow-all permission rule. The settings file replaces the default settings location for that run, so it does not touch the operator's own settings.
- Without credentials, `-x` still exits 1 after about 10 s (`Login failed: The operation timed out.`). That run does not validate the settings file first: a file with an invalid rule fails the same way.
- With a bogus `AMP_API_KEY`, `-x` (stdin from /dev/null, the allow-all settings file) printed nothing and was killed by the outer timeout at 60 s. **Condition 2 is not met.**

Amp stays deferred until a bad credential fails within a bounded time, or the relay enforces a deadline for Amp. The startup deadline added by #24798 covers codex, cline, and pi. Once Amp has a bounded failure path, the slice can wire `amp --settings-file <hive-written file with an allow-all permission rule> -x PROMPT` with stdin from /dev/null, following #23841, and its probe must be `AMP_API_KEY` or a stored login, since `amp --version` succeeds unauthenticated.

#### Third pass, same day (#24795)

Checked against `@ampcode/cli` 0.0.1797523251-g6f595b (released 2026-12-17T16:00Z) with a fresh `HOME`, after the relay startup deadline (#24793, PR #24798) merged.

- The second pass's posture check still holds: an invalid rule `action` exits 1 listing `allow|reject|ask|delegate`, and an allow-all rule passed with `--settings-file` answers `action: allow`, `source: user`.
- But every `-x` run that uses such a file now prints this to stderr first: `Warning: Permission rules (amp.permissions, amp.guardedFiles.allowlist, and amp.dangerouslyAllowAll: false) are deprecated and will be removed on December 4, 2026. Use a plugin to control tool use instead`. That date has passed, so this route can disappear in any release. A slice wired to it would not meet the flag-honoring bar for long.
- The other routes do not grant the posture. The hidden `--dangerously-allow-all` flag still parses (`=banana` is an unknown option, exit 1), but with it `amp permissions test Bash` still answers `action: ask` from the built-in rule. A settings file with `"amp.dangerouslyAllowAll": true` gets the same answer.
- With a bogus `AMP_API_KEY`, `-x` still hangs: plain, `--stream-json`, and `--timings` runs were all killed by a 40 s outer timeout with nothing on stdout. Without a key, `-x` still exits 1 after about 13 s (`Login failed: The operation timed out.`).
- The startup deadline from #24793 does not cover this hang. It is cleared by the first byte on stdout **or stderr**, and the deprecation warning arrives on stderr before Amp hangs. Plain `-x` also prints the answer only at the end, so a healthy run would be silent until it finishes. That rules plain `-x` out of `HEADLESS_STREAMING_BACKENDS` in any case.

Amp stays deferred, and the next step depends on upstream Amp. A slice needs a per-run unattended posture that is both validated and not deprecated, for example a documented `--dangerously-allow-all` that `amp permissions test` reflects, or a verified plugin-based equivalent. It also needs a bad credential to fail within a bounded time. Teaching the relay to skip Amp's warning when it applies the deadline would fix only the second gate. It would also tie the relay to wording that Amp calls temporary.

### OpenClaw re-verification (2026-12-17)

Checked against `openclaw` 2026.12.13 (f3484c0) with a fresh `HOME`.

- `openclaw agent exec` now has `--config-override <json>`. The help text says it overlays a JSON object on the run's config, can be repeated, and does not save changes. This is the per-run overlay that slice 2 was waiting for.
- The overlay is validated. `--config-override '{"tools":{"exec":{"mode":"banana"}}}'` exits 1 with `Invalid option: expected one of "deny"|"allowlist"|"ask"|"auto"|"full"`. So `{"tools":{"exec":{"mode":"full"}}}` passes the flag-honoring bar as a parsed value.
- `--config-override` cannot be combined with `--auth-env-only` (exit 1). A hive invocation therefore cannot pin credentials to the environment and set the posture per run at the same time.
- The effective exec policy is the host approvals policy, stored persistently in `~/.openclaw/state/openclaw.sqlite`, intersected with the requested `tools.exec` policy (`openclaw exec-policy show --json`). A per-run `mode: full` therefore cannot widen a host that an operator set to `cautious`. On a fresh host the defaults are already `mode full`, `ask off`.
- Without a provider key, a run exits 1 in about 16 s with `No route-compatible authentication source is configured for openai.`
- With a bogus `OPENAI_API_KEY` and `--timeout 60`, the run was still going after 150 s, when the outer timeout killed it.

OpenClaw stays deferred. A T3 slice could wire `agent exec --config-override '{"tools":{"exec":{"mode":"full"}}}' --model MODEL prompt` with stdin from /dev/null. First, a bad credential must fail within a bounded time, or the relay must enforce its own deadline. The PR must also state that host approvals can narrow the posture, which is safe because it only narrows it, and that ambient stored credentials are used.

That slice has since landed: the relay startup deadline (#24793, merged as #24798) bounds the silent bad-credential retry, and openclaw is registered in slice 3 below.

## Slice 3: openclaw (#24794)

Registered as a T3, headless-only, host-installed backend per the re-verification above, once its two blockers cleared: the per-run `--config-override` overlay exists and is validated by the CLI, and the relay startup deadline (#24793 / #24798) bounds the silent bad-credential retry that previously hung past 150 s.

- Argv: `openclaw agent exec --config-override '{"tools":{"exec":{"mode":"full"}}}' --model MODEL prompt`, stdin closed by the generic headless spawn (the /dev/null shape). The overlay value is validated by the CLI (invalid mode exits 1, re-confirmed against 2026.12.13), so it meets the flag-honoring bar.
- The overlay is NOT combined with `--auth-env-only` (the CLI rejects the pair, re-confirmed: exit 1), so runs use ambient stored credentials. The PR states this explicitly, as the re-verification required.
- Host approvals persisted in `~/.openclaw/state/openclaw.sqlite` intersect the requested `tools.exec` policy (`openclaw exec-policy show --json`: "Effective exec policy is the host approvals policy intersected with requested tools.exec policy"), so they can narrow, never widen, the per-run posture.
- Credential probe is honest: `openclaw models status` lists every effective auth source (stored profiles and provider env keys alike) and lists none when no route-compatible source is configured; `openclaw --version` exits 0 unauthenticated and a no-key run takes ~16-20 s to fail, so neither is a probe.
- Refusal gate: local mode refuses without `HIVE_OPENCLAW_DANGEROUSLY_RUN_UNCONFINED=1`; container mode refuses up front (not in the contributor image, not in K8S_HEADLESS_BACKENDS, per decision 1).
- Openclaw joins HEADLESS_STREAMING_BACKENDS so the startup deadline bounds the silent bad-credential retry; no end-to-end healthy task run is claimed (no valid credential was available for one, same caveat as slices 1 and 2).

## Out of scope as backends

No headless CLI task shape: Claude Cowork, Roo Code, Continue, Devin, OpenDesign, Cursor desktop. Antigravity IDE and Kiro IDE are reached by 9Router through MITM interception, not by a CLI hive can launch; agy already covers Antigravity CLI. Names with no upstream binary evidence yet (jcode, ForgeCode, Smelt) need a binary and docs link before discussion. CodeWhale has since been identified as the renamed DeepSeek TUI and is registered (slice 2).

## Decisions requested

1. Resolved by a maintainer on #23833: the new backends stay **host-installed**. They are not added to the contributor image, they remain host CLIs found by the credential probe, and they stay out of K8S_HEADLESS_BACKENDS. A pinned layer would add about 250 MB per backend plus pin maintenance for each release, and container mode does not need these backends today. Checksum discipline stays on the omp and muse layers that ship inside the image. Revisit image installs only if container-mode use of these backends becomes real. Each further backend family lands as its own slice, one PR each, with the evidence that src/docs/backend-support-tiers.md requires.
2. Resolved on #24796 (option A): Qwen Code **stays T3 refusal-gated**. No code changes now. Hive promotes qwen to T2 only after an upstream qwen release makes `qwen --sandbox <invalid>` exit non-zero. The promotion PR then wires `--sandbox` and carries a transcript from that release, showing an invalid value rejected with a non-zero exit and a valid value honored, as criterion 3 of src/docs/backend-support-tiers.md requires. Wiring a container boundary first (option B) was not chosen, because it conflicts with decision 1 (host-installed, not in the image).
3. Resolved on #24797 (option A, the recommended one): crush stays **T3 refusal-gated**. No code changes: `crush run -y` keeps its unconfined-local opt-in (`HIVE_CRUSH_DANGEROUSLY_RUN_UNCONFINED=1`), `-yy` stays unwired, and src/docs/backend-support-tiers.md makes no denylist claim. This choice is reversible. A T2 denylisted claim needs its own implementation issue that audits the vendor deny patterns at a pinned crush version, adds tests showing that representative dangerous commands are refused, and attaches the audit to the tiers doc.

## Acceptance (slice 1)

Shell and Go backend lists agree; every new backend declares a local posture; unconfined backends refuse local launch without their own opt-in; relay headless argv tests build the exact one-shot invocations; the PR body carries tier claims per path plus flag transcripts. Non-goals: model capability claims, image installs, interactive pane support for headless-only backends, assignment or trust changes.
