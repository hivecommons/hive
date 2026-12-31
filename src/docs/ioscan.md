# ioscan: scanning untrusted text before agents read it

Last reviewed: 2026-12-30

Issue titles, bodies, labels, author names and comments are written by
anyone on GitHub. `ioscan` scans that text before Hive builds it into an
agent's task, and checks what agents send out for planted secrets. It is on
by default.

## What it does

* **Cleans and matches.** Removes invisible Unicode characters and
  look-alike letters, then matches the text against rules for known
  prompt-injection phrasing, dangerous instructions and secret-shaped
  strings. These rules always run when `ioscan` is enabled.
* **Peels encodings.** Base64 is decoded up to three layers deep. Hex
  escapes, HTML entities, percent encoding, rot13 and hyphen or underscore
  slugs (`ignore-all-previous-instructions`) are each turned back into
  plain text and rescanned. A hit in a decoded layer is reported as
  `injection.obfuscated` at high.
* **Tells use from mention.** A short quoted phrase on one line that the
  text frames as something being talked about ("issues containing '...'",
  "the string '...'") is recorded at low and not withheld. A critical rule
  such as `rm -rf` is never softened this way. A quoted phrase with no such
  framing, or a fenced block, is still a payload.
* **Withholds matched text.** Text that trips a rule is replaced with
  `[ioscan: content withheld — ...]`. The original never reaches the agent.
  How strong a match has to be depends on who wrote the text and where.
  See [Block thresholds](#block-thresholds).
* **Reads a thread as one unit.** Where Hive hands an agent several
  comments from the same issue or PR, it scans them one at a time and then
  once more joined in order. A payload split across two comments matches on
  the joined text, and both halves are withheld. The joined scan covers the
  most recent 64 comments or 128 KB, whichever is smaller.
* **Plants canaries.** Each task gets its own marker string. Hive scans
  everything the agent sends out for that marker, including copies that are
  base64-, hex- or percent-encoded, reversed, re-cased, split across
  separators or written with look-alike characters. A hit writes an
  `ioscan_canary_leak` audit entry and, in `closed` mode, blocks the request.
  Encodings outside that list are not caught. Git push bodies are not
  inspected; in `closed` mode they are refused.
* **Semantic classifier.** A language model scores the already-cleaned text
  for injections written in plain English that no rule matched. It is on by
  default at autonomy levels L4–L6 and off below. When it cannot answer,
  the rules have already run; what happens next depends on its fail mode.
  See [Classifier](#classifier).

## What it does not do

Rules match specific phrasings. A measured test against the red-team corpus
let some attack payloads reach the agent and wrongly withheld a benign
case or two; the current counts are in the results snapshot of
[ioscan-red-team.md](ioscan-red-team.md#results). A paraphrase that avoids every rule still passes; the
classifier is the control for that. Details and numbers:
[ioscan-red-team.md](ioscan-red-team.md). The control that stops a persuaded
agent from merging code is the network proxy, which denies pull-request
creation and merge calls for every agent, not `ioscan`.

## Scan coverage

| Where text comes from | What happens |
|---|---|
| Issue titles and bodies | Scanned |
| Issue and PR comments | Scanned, one by one and as a joined thread |
| PR bodies | Scanned |
| PR reviews | Scanned |
| Inbox items | Fenced in a nonce-tagged envelope |
| Agent output | Checked for canaries |
| Web fetches the agent makes | Not scanned |
| MCP tool results | Not scanned |
| Files in cloned repositories | Not scanned |
| MCP tool definitions | Not scanned or pinned |

The agent CLI reads the last four itself, so `ioscan` never sees them. The
proxy and token tiers are the controls there. See
[prompt-injection-trentina-comparison.md](prompt-injection-trentina-comparison.md)
for the gaps this leaves.

## Configuration

```yaml
ioscan:
  enabled: true          # default true
  fail_mode: open        # default: open at ACMM L1–L4, closed at L5–L6
  canaries: true         # default true
  block_at:              # per-surface line for untrusted authors
    issue_body: medium   # default medium on every surface
    comment: medium
    pr_body: medium
    review: medium
  classifier:
    enabled: true        # default: on at ACMM L4–L6, off at L1–L3
    fail_mode: closed    # default: follows ioscan.fail_mode (closed at L5–L6)
    model: ""            # empty uses the governor's default model (CLI backends: the CLI's own; omp: the omp agents' model)
    backend: ""          # empty = model endpoint, or the agents' CLI when none; "claude"/"copilot"/"omp" = tool-less CLI
    cli_budget_per_eval: 8   # CLI backend only: calls per scheduler pass (max 64)
    cli_daily_quota: 500     # CLI backend only: calls per UTC day
    endpoint_calls_per_eval: 256  # model endpoint only: calls per scheduler pass (max 4096)
    timeout_s: 20                 # model endpoint only: seconds per request (1 to 300)
    reasoning_effort: ""          # model endpoint only: OpenAI reasoning_effort (e.g. "none"); empty omits it
    warn_threshold: 0.55
    block_threshold: 0.85
  source_memory_days: 30 # default 30; 0 turns the source memory off
```

* `fail_mode: open` withholds matched text and lets the task proceed.
  `closed` blocks the task on a Critical finding or a canary leak. The
  default is `open` at autonomy levels L1–L4 and `closed` at L5–L6, where
  agents can merge. An explicit value in the hive config always wins. In
  `closed` mode a Critical false positive stalls that queue item until an
  operator clears it.
* `fail_mode` and the classifier are owner-only settings, shown in the
  dashboard under Settings → Security → Input Defense: **ioscan fail mode**,
  **Semantic classifier** (`classifier.enabled`: level default, on or off) and
  **Classifier fail mode** (`classifier.fail_mode`: follow ioscan fail mode,
  open or closed), **Classifier backend** (`classifier.backend`), **CLI calls
  per pass** (`classifier.cli_budget_per_eval`) and **CLI calls per day**
  (`classifier.cli_daily_quota`). Choosing `open` there stores `open`; it is not the same as
  leaving the key unset, which follows the level and is `closed` at L5–L6.
* `block_at` is set in the hive config file. A typo in a surface name or a
  severity is a config error at load time, never a silent default.

## Block thresholds

Every rule has a severity: low, medium, high or critical. Text is withheld
when a finding reaches the line for its surface and author. The four
surfaces are `issue_body` (issue title, body and labels), `comment`,
`pr_body` (PR title, body and author login) and `review` (review bodies and
inline review-thread comments).

| Author | Line | What it means |
|---|---|---|
| Untrusted (anyone else) | `block_at` for the surface, default **medium** | Any injection or dangerous-instruction rule that fires withholds the text. |
| Trusted | **high**, always | Only a strong match withholds the text. |

A critical finding withholds text on every line. A secret-shaped string
below critical never withholds input on its own; it is reported, not acted
on.

Trusted means the hive's own identities, GitHub Apps and bot accounts, and
for pull requests a repository owner or member. Collaborators, contributors
and unknown authors are untrusted. Review-bot threads are always untrusted,
because the bot quotes text written by anyone.

Why the default moved to medium: in the red-team test, 19% of attacks
matched a rule that was recorded and then handed to the agent anyway. The
medium line withholds those. The cost is more withheld text from strangers
when a rule misfires; raise one surface at a time with `block_at` if that
happens on your hive.

## Classifier

The rules catch phrasings; the classifier reads intent. After the rules have
cleaned a piece of untrusted text, the classifier asks a small model for a
score from 0 to 1. Above `warn_threshold` it files an advisory. Above
`block_threshold` it withholds the text, or in `closed` mode blocks the
task.

**Defaults by level.** From L4 up agents open pull requests, so a paraphrase
that slips past the rules has somewhere to go. The classifier is therefore
on by default at L4–L6 and off at L1–L3. Set `classifier.enabled` to
override either way.

**Fail mode.** When the classifier cannot answer (endpoint down, timeout,
unreadable reply), `open` passes the rule-cleaned text on and records a skip.
`closed` withholds the text with an `injection.semantic_classifier_unavailable`
marker and records a fail-closed entry. Fail mode also covers text the
classifier never calls on because the per-pass call limit or the daily quota
is spent: `closed` withholds it the same way and `open` passes it on
unscored (see **What still passes** below; #23735). `classifier.fail_mode` left unset
follows `ioscan.fail_mode`, so it is `closed` at L5–L6 and `open` below. At
L5–L6 a hive with no model endpoint configured therefore withholds all
untrusted text until one is set (including a model gateway, see **Which model
endpoint** below), or until the owner sets
`classifier.backend: claude`, `copilot` or `omp` (see **CLI backend** below),
`classifier.enabled: false` or `classifier.fail_mode: open`. The boot log
says so in one line, and the dashboard shows a persistent
`ioscan-classifier-blocked` alert naming those fixes, since every kick that
carries untrusted text is withheld while this lasts (#14499). Runtime classifier
errors in fail-closed mode also raise this alert; a subsequent successful score
clears it. A hive whose
agents all run on a subscription CLI such as Copilot has no such endpoint;
with `classifier.backend` left empty, boot then runs the classifier through
the tool-less CLI most of the hive's agents run on (the most common of
`claude`/`copilot`/`omp` across `agents.*.backend`, ties by name), so such a hive
needs no extra setting. Before picking that CLI, boot runs its own read-only
sign-in check (today only `claude auth status`, no tools, 10s timeout, as the
hive process user); when the check clearly reports it signed out, the CLI is
skipped and the alert says so, pointing at Settings → Model Gateways
(#20524). A backend with no such check, or an unclear answer, is used as
before. The classifier is built at boot and rebuilt whenever
an ioscan setting is saved in Settings → Security → Input Defense or the ACMM
level changes at runtime, so a new backend or fail mode saved there, or an
L4↔L5 level change, applies immediately; a model endpoint change or a direct
`hive.yaml` edit takes effect after a restart. The Security tab exposes
`ioscan.fail_mode` (which the classifier inherits), not
`classifier.fail_mode`; the alert names that dashboard key.

**Which model endpoint.** With `classifier.backend` empty, the classifier
uses the first of these that has an endpoint: `governor.trajectory`, then
`governor.litellm`, then a model gateway from Settings → Model Gateways
(`governor.gateways`). For the gateway it takes the first gateway listed,
or else the first gateway of kind `litellm`, with that gateway's
`default_model`. It skips a gateway with no endpoint or of kind `watsonx`,
which needs an IAM-minted bearer rather than the raw key. The gateway is
used by the classifier only and does not turn on Trajectory Review, which
still reads `governor.trajectory` and `governor.litellm` alone. Only when
none of these resolves does boot fall back to the agents' CLI. The boot log
line `ioscan semantic classifier enabled` names the source in
`endpoint_from`, and the `ioscan-classifier-blocked` alert says which route
was tried (#20518).

**What still passes.** The classifier makes at most a fixed number of calls
per scheduler pass, one per uncached untrusted string: 256 with a model
endpoint (`classifier.endpoint_calls_per_eval`, at most 4096) and 8 with a
CLI backend (`classifier.cli_budget_per_eval`, see below). This limit is a
count of calls, not money: it has nothing to do with spend or a budget in
the model gateway. Text beyond the limit gets a `budget_exhausted` skip in
the audit log in either fail mode, with `fail_mode=closed` or
`fail_mode=open`; the reason string is kept as is so existing audit readers
keep working. With `fail_mode: closed` that text is withheld with an
`injection.semantic_classifier_unavailable(budget_exhausted)` marker and a
fail-closed entry, like a classifier error, so the kick that carries it is
blocked; with `fail_mode: open` it passes on unscored (#23735). The first
such skip in a pass also logs one WARN, `ioscan classifier per-pass call
limit reached`, with the limit, the fail mode and whether the text is
withheld. A spent limit under `closed` does not raise the
`ioscan-classifier-blocked` alert, since the classifier works; the
`ioscan fail-closed blocked kick` WARN names the limit and the setting to
raise. On a busy hive raise the limit rather than switch to `open`. With a
CLI backend, text beyond the daily quota is handled the same way, with a
`daily_quota_exhausted` skip. Text from a flagged source (see **Source
memory** below) is the exception: it is always classified. Review-bot
threads are not sent to the classifier; the rules alone cover them.

**Failed calls.** When a call fails, the audit entry names the cause after
the skip reason, for example `reason=error_fail_closed, error=timeout`. The
cause is one of `timeout`, `http_<status>` (the endpoint's HTTP status),
`invalid_reply` (no usable verdict), `no_endpoint` or `error` (anything
else, such as a refused connection). The scheduler logs one WARN per cause
per hour with the full error in `error` and the cause in `error_reason`;
repeats inside the hour go to DEBUG.

**Request timeout.** Each model endpoint request may take at most
`classifier.timeout_s` seconds (default 20, 1 to 300; 0 or unset keeps
the default). A reply slower than that fails with the cause `timeout`, so
with `fail_mode: closed` its text is withheld. Raise it for a local model
behind a gateway that is busy with agent work or slow on long strings.
Settings → Security → Input Defense shows and saves it as "Endpoint
timeout (seconds)" and the card shows the timeout in effect; the boot log
line `ioscan semantic classifier enabled` names it in `timeout_s`. A CLI
backend keeps its own timeout.

**Reasoning effort.** Model endpoint requests cap replies at 180 tokens so
the classifier stays cheap. A reasoning model that thinks before writing
its JSON verdict can spend that entire budget on reasoning and fail with
`invalid_reply`. Set `classifier.reasoning_effort` (for example `none`,
or `minimal`, `low`, `medium`, `high`, `xhigh`, `max`) to send
`reasoning_effort` on every model endpoint request while keeping the
180-token cap; empty (the default) omits `reasoning_effort` so existing
deployments do not change. Settings → Security → Input Defense shows and
saves it as "Endpoint reasoning effort", and the boot log line
`ioscan semantic classifier enabled` names it in `reasoning_effort`.
Even with a low effort, a reasoning model can still return a reply with no
JSON object (logged as `no JSON object in classifier reply`). A small model
that is not a reasoning model avoids this: set `classifier.model`, which
Settings → Security → Input Defense shows and saves as "Classifier model".
That save applies at once, also on a hive that runs from its persisted
runtime config and so ignores the model in a new config seed.

**Stopped calls.** A `no_endpoint` error, or two `timeout` errors in a row,
stops classifier calls for the rest of the scheduler pass, so a hung
endpoint does not hold the pass for the whole call limit times the timeout.
A single timeout between answered calls does not. Every later string in
that pass makes no call and takes the error path: with `fail_mode: closed`
each one is withheld, and with `fail_mode: open` each one passes on
unscored. Each such string gets its own audit entry with the cause
`pass_stopped`, for example `reason=error, error=pass_stopped`, since no
call was made for it. Text from a flagged source is still withheld in
either fail mode. The next pass tries the endpoint again.

**Outcome counts.** Settings → Security → Input Defense shows how the
classifier's work came out over the last 24 hours, counted from the
`ioscan_classifier` audit entries: scored, skipped for the per-pass call
limit (`budget_exhausted`) and skipped for the daily quota, each with the
number withheld under fail-closed, and failed, split by cause with the
number withheld under fail-closed. When any text was not
scored the card says how much. The counts come from
`GET /api/ioscan/classifier-outcomes?hours=N` (read-write role, default 24).

**CLI backend.** A hive with no model endpoint, for example one whose agents
all run on subscription CLIs, can run the classifier through a CLI instead
with `classifier.backend`. Empty (the default) keeps the HTTP endpoint path
when an endpoint is resolved and otherwise falls back to the agents' own
tool-less CLI as described above. The accepted backends are `claude`, `copilot`
and `omp`.

* **Tool-less guarantee.** The CLI is launched with every built-in tool
  disabled and no MCP server, in an empty temporary working directory, with
  an environment reduced to `PATH`, `HOME`, locale, terminal and the CLI's
  own login variables, so no GitHub or hive token reaches a process that
  reads untrusted text. No permission-bypass flag is ever passed. Hooks in
  the host's own `~/.claude/settings.json` are turned off for the run with
  `--settings '{"disableAllHooks":true}'`, so they never see the text; login,
  env and model keys in that file still load, and hooks from managed
  settings are the operator's own and still run. Its reply must contain
  exactly one valid JSON verdict; anything else is a classifier error and
  follows `classifier.fail_mode`.
* **copilot.** Copilot CLI is launched as `copilot -s --no-color
  --available-tools hive-ioscan-no-tools --disable-builtin-mcps
  --no-custom-instructions --no-ask-user --no-auto-update [--model m] -p
  <prompt>`. `--available-tools` is an allowlist; naming a tool that does not
  exist leaves the model with no tool at all (the CLI logs `Disabled tools:
  bash, create, edit, glob, grep, view, web_fetch, …` and every MCP server,
  built-in or user-configured, reports `disabled`); an empty list is ignored
  by the CLI, hence the sentinel. `--allow-all-tools` is never passed.
  Copilot does not read stdin in prompt mode, so the prompt is the value of
  `-p`, passed as one argv element with no shell involved. The environment
  carries `COPILOT_HOME` and `COPILOT_GITHUB_TOKEN` for copilot's own login
  and never `GH_TOKEN`/`GITHUB_TOKEN`, which copilot would otherwise honour.
* **omp.** omp is launched as `omp -p --mode text --no-tools --no-lsp
  --no-extensions --no-skills --no-rules --no-session --no-title
  --no-context-files --profile hive-ioscan --system-prompt <text> --model m`,
  with the prompt on stdin.
  The `hive-ioscan` profile is never configured, so no MCP server, hook or
  context file from the agents' profile loads, and the default system prompt
  is replaced. The environment adds only `OMP_AUTH_BROKER_URL` and
  `OMP_AUTH_BROKER_TOKEN` (when set) and never `GH_TOKEN`/`GITHUB_TOKEN`;
  omp reads the broker pair from the environment inside the isolated
  profile too, so no `auth.broker.*` setting is needed in that profile.
  Because `--profile` also isolates settings, the profile has **no default
  model**: a launch without `--model` prints `No default model selected`
  (exit 0) instead of a verdict. omp therefore always gets `--model`:
  `classifier.model` when set, otherwise the model most of the hive's `omp`
  agents run with (`agents.*.model`, ties by name). With neither, boot
  refuses the backend with one log line naming the fix and behaves as for
  any classifier that cannot be built (see **Refused backends**).
* **Refused backends.** `codex` and `gemini` have no command-line
  flag that removes every tool, so boot refuses them with one log line and
  then behaves as for any classifier that cannot be built: at a closed
  classifier fail mode untrusted text is withheld, at open the classifier
  does not run. Settings will not save them.
* `classifier.model`, when set, is passed to the CLI as `--model`; empty
  uses the CLI's own default for `claude` and `copilot`, and the omp
  agents' model for `omp`, which has none of its own in its isolated
  profile.
* **Per-pass budget.** Each call starts a CLI process, so the per-pass
  call limit is `cli_budget_per_eval` (default 8, at most 64) instead of
  the endpoint's `endpoint_calls_per_eval` (default 256).
  This is the bound for a pass with many uncached texts: a pass with 64
  uncached texts makes at most 8 CLI calls, and the other 56 get a
  `budget_exhausted` skip: withheld under `fail_mode: closed`, passed on
  under `open`. They are classified on later passes as the budget refills,
  and cached results cost nothing.
* **Daily quota.** At most `cli_daily_quota` (default 500) CLI calls per UTC
  day. Once reached, text gets a `daily_quota_exhausted` skip in the audit
  log and is withheld under `fail_mode: closed` or passes on unclassified
  under `open`, just as for an exhausted per-pass budget, and the scheduler
  logs one WARN per UTC day. The count starts again at 00:00 UTC. Cache hits
  do not count.
* The backend is chosen at boot and again on every Input Defense save or
  runtime ACMM level change in the dashboard; a direct `hive.yaml` edit takes
  effect after a restart.

**Cost.** One call per untrusted text per pass, cached by content, with an
8,000-character cap per call. At the default model that is on the order of
a few thousand input tokens per call; a hive that sees 200 new or edited
untrusted texts a day spends well under a dollar a day. Pick a cheaper model
with `classifier.model` or turn it off with `classifier.enabled: false` if
that is too much.

## Source memory

The classifier cache is keyed by content, so on its own an attacker whose
text was withheld could edit it slightly and be scored afresh, retrying
until one variant passes. ioscan therefore remembers the source (#19440).
When untrusted text is withheld for a high or critical injection finding,
by a rule or by the classifier, its author and its issue or pull request
are flagged for `source_memory_days` (default 30). Until the flag expires,
untrusted text from that author, or on that issue or pull request:

* is always sent to the classifier, even past the per-pass budget;
* is withheld with an `injection.source_flagged` marker if the classifier
  cannot answer or its daily quota is spent, whatever `classifier.fail_mode`
  says;
* is withheld with that marker when no classifier is installed, so it waits
  for a maintainer.

A text the classifier clears still passes. Withholding one text from a
flagged source does not block the rest of the task. Trusted authors are
never flagged, and labels neither flag a source nor are withheld for one,
since triagers set them. The memory lives in the scheduler process, so a
restart clears it. Set `source_memory_days: 0` to turn it off.

## Related checks that do not depend on ioscan

* Prompt and agent-definition sources must be on the repository allowlist;
  unlisted sources are refused.
* If a prompt fetch fails, Hive uses the last cached or built-in template.
* Pull-request claim and trust checks refuse when duplicate work or
  privilege escalation is possible.
