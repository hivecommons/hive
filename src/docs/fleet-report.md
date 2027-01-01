# Fleet self-reporting (`governor.fleet_report`)

A hive can report *its own* hive-attributable failures upstream to
`hivecommons/hive`, so a defect that shows up across many hives gets noticed
without every operator filing the same issue by hand.

Because this files issues on a public repository from your hive, it is
**off by default** and the dry-run preview is designed to be read before you
turn it on. This page is the reference for what it sends, when, and what it
never sends.

## The opt-in

```yaml
governor:
  fleet_report:
    enabled: true              # tri-state; unset = hosted on, self-hosted off
    repo: hivecommons/hive     # default
    max_per_day: 5             # cap on NEW issues per 24h (joins never count)
    file_upstream: false       # legacy alias for enabled: true
```

`enabled` is a tri-state ([#11868](https://github.com/hivecommons/hive/issues/11868)):

- **unset** (the default) resolves to **on** for hub-managed hives — those
  booted with `HIVE_HEARTBEAT_KEY` by the hub, which run under the
  hivecommons-hive GitHub App and so can write to `hivecommons/hive` — and
  to **off** (dry-run) for self-hosted hives whose PAT is scoped to their
  own repos;
- `enabled: false` forces dry-run everywhere;
- `enabled: true` (or the legacy `file_upstream: true`) forces filing.

The cap and the minimum gap between filings also apply when a hosted spoke
relays through the hub: an exhausted spoke sends a join-only request, the hub
answers `create_deferred` when there is no existing issue to join, and the
spoke records the deferral and retries next cycle.

Dry-run means the hive evaluates everything, shows you the reports it
*would* file on the dashboard, and writes nothing upstream. The publish path
returns immediately when dry-run is set, before any GitHub client is touched.
There is one knob, and it is all-or-nothing: there is no per-trigger opt-in.
The same settings are exposed in the dashboard under Settings → Governor →
"Self-Reported Issues" (owner role) and over
`GET`/`PUT /api/config/governor/fleet-report`.

## The three triggers

A report is only ever built from evidence marked **attributable** — evidence
the hive believes points at hive's own behaviour rather than at your repos,
your prompts, or your infrastructure. Non-attributable evidence never produces
the report under a trigger.

### `acmm-shortfall`

Fires when an ACMM criterion has been unmet for **two or more weekly epochs**
(`PersistentUnmetEpochs = 2`) *and* there is attributable evidence to explain
it. The two-epoch requirement means a single bad week never files anything.

The point of this trigger is the pairing: "this hive cannot reach an ACMM bar,
and here is the hive-attributable reason why". A shortfall with no attributable
evidence is treated as an **operator** concern instead — it is surfaced to you
on the dashboard and is not reported upstream.

**Always the self-report tracker, never a standalone issue**
([#13470](https://github.com/hivecommons/hive/issues/13470)). A shortfall is
filed in one of two ways, and neither is a `Fleet report:` issue:

- When this hive already has an open `[selfreport]` tracker about the same
  component (a `runtime-error` entry, or an earlier shortfall that opened the
  tracker itself — open, not recovered, not found closed), the shortfall
  posts one short comment there — "ACMM shortfall rolled up from **<hive>**
  (<version>): `<component>` (<error class>) is blocking criterion
  `<criterion>` — <count>" — and its state entry points at that tracker. The
  roll-up is re-posted only when its text changes.
- Otherwise the shortfall **opens the tracker**: a
  `[selfreport] acmm-shortfall: <component> blocks <criterion>` issue with the
  same identity rows, owners, spoke link, `Affected hives` block and
  (when the evidence carries any) scrubbed diagnostics a `runtime-error`
  report has, plus an `## ACMM shortfall` section naming the criterion. A
  second criterion blocked by the same component then rolls up onto it. When
  the tracker is closed the next persistent shortfall opens a fresh one; a
  fingerprint closed upstream inside the 7-day cooldown is not re-filed.

The standalone `Fleet report: <component> blocks <criterion> [<fingerprint>]`
format is retired. Nothing on a current build renders it, the hub relay
refuses it from a spoke that still does (below), and the hive that watches
the report repo closes any that still land.

### Retired: `hive-code-defect` and every standalone `Fleet report:` issue

Until [#13470](https://github.com/hivecommons/hive/issues/13470) a third
trigger synthesised "agent stall", "agent crash loop" and "CI-poll nudge"
evidence from bare dashboard counters (`StallNudges`, `Restarts`,
`CIPollNudges`) and filed it as `Fleet report: … hive-code defect` issues with
no identity, owners, spoke link or diagnostics — nobody could act on them
(hivecommons/hive#13465 is the canonical example; over 14 days 12 of 18 such
reports were closed by the bot itself and about a third reached a fix,
against about 82% for self-reports). Those conditions are now `runtime-error`
classes (`agent_stall`, `agent_crash_loop`, `ci_poll_nudge`, below), observed
at the moment the agent manager or watchdog sees them, with the kick/pane
context attached. A persisted state entry for the retired trigger is pruned
on the next evaluation; nothing is filed or recovered under it.

A spoke still running a pre-#13470 build (hivecommons/hive#13567 came from
`5.186.4-22-g20cec0241`) can still *ask* for a standalone issue. Two guards
make sure it never gets one:

- **Hub relay.** `POST /api/selfreport/ingest` recognises the retired
  `Fleet report:` title. With no open issue for the fingerprint it looks for
  the relaying hive's open `[selfreport]` tracker (open, `hive/selfreport`,
  body carrying that hive's `<!-- hive:selfreport … hive=<id> -->` marker)
  and folds the payload onto it as one comment (the original report inside
  `<details>`), answering `200 {"joined": true}`. With no tracker it answers
  `410 Gone {"reason": "legacy_standalone_retired"}` and logs the spoke's
  version; the spoke records an upstream-write failure and retries next
  cycle, which is a log line, not an issue. Neither path creates an issue.
- **Governor sweep.** A spoke whose own credential can write to the report
  repo files directly and never touches the hub, so the hive that watches
  `hivecommons/hive` runs an hourly sweep: one search for open issues titled
  `Fleet report:` authored by a Bot account and carrying the
  `<!-- hive-fleet-fingerprint:… -->` marker, each closed as `not_planned`
  with a comment pointing at #13470 (at most 5 per pass). An issue a person
  reopened (`state_reason: reopened`), a human-authored one, or one without
  the marker is left alone.

### `runtime-error`

Unusual runtime errors the hive notices in itself. "Unusual" is an explicit
allow-list of classes defined in `pkg/fleetreport/runtime.go`; a condition
only becomes a report once it crosses that class's threshold, and the report
title is `[selfreport] <class>: <short message>`.

| Class | Fires when | Severity |
|---|---|---|
| `restart_storm` | the restart-storm breaker pauses an agent. Message carries the pause reason (`restart-storm: <cause>`); diagnostics add the restart count inside the breaker window against the pause threshold, the recent restart reasons with their counts (at most five, remainder summarised), and the agent's last error when it differs from the cause. Everything is bounded and scrubbed before storage | high |
| `kick_failed_repeatedly` | ≥3 consecutive undeliverable kicks for one agent *after* the busy-no-activity stall restart has been attempted (or that restart itself errored) — i.e. the recovery did not bring the session back; kicks that fail before the restart are a dashboard/log warning only | medium |
| `panic_recovered` | a dashboard handler recovered from a panic | high |
| `model_discovery_degraded` | model discovery has been failing for >1h (excluded, audit-log only: copilot serving the HTTP catalog because the SDK helper is absent (#11868), and copilot `Not authenticated` because the operator has not completed the dashboard Copilot Login (#12947), and copilot `not licensed to use Copilot` 403s, a seat problem on the reporting hive (#13206)) | medium |
| `inference_auth_failed` | 401/403 from an inference backend (LiteLLM, Copilot) | high |
| `inference_backend_auth_failure` | the inference proxy repeatedly logs `inference backend auth failure` after an upstream 401, including after a retry with a rotated key when applicable. Check the configured backend credential and the local log's `key_source`, `key_changed_since_start` and `cause` (the gateway's 401 body, one line, at most 200 bytes, with the presented key and other secrets redacted); renew or correct the credential without sharing it. Log-fed: ≥5 warnings in 10 minutes, clears after 20 quiet minutes. This identifies an operator credential failure, not a confirmed Hive code defect | high |
| `advisory_post_failed` | the advisory digest could not be posted (rate-limit skips excluded) | medium |
| `agent_stall` | ≥3 consecutive "continue" nudges sent to one agent after a kick without the pane moving; a credited stall recovery (the pane moves before the next kick) clears the streak. Message carries the nudge count, last kick time and frozen pane hash; diagnostics carry agent, lane, backend, counters and a scrubbed 15-line pane tail (#13470, was the hive-code-defect "agent stall") | medium |
| `agent_crash_loop` | the watchdog latches an agent as crash-looping and pauses it (acting mode only — observe mode would re-count every sweep); the healthy-window reset clears it. Diagnostics carry the classifier detail, failure count/cap, backoff ladder and healthy-reset window (#13470, was "agent crash loop") | high |
| `ci_poll_nudge` | the harness sent a non-monitoring agent the stop-polling-CI nudge (at most one per kick); reviewer, CI-maintainer and quality lanes are exempt because reading CI status across PRs and repositories is their assigned work. Only a command line run more than once since the kick counts as polling (#14016): a sweep that reads each of several PRs' checks once does not cross the count threshold. A self-report fires only after an eligible agent ran ≥2 such repeated polls since the kick — a single nudged poll or a sweep does not trigger a report. One per 24h window; message carries polls since kick / time since kick / nudges since boot, diagnostics the scrubbed pane tail plus the repeated CI-status command lines with their counts (#14289; #13470, was "CI-poll nudge") | low |
| `issue_request_stuck` | an issue/comment/label request file in the relay queue (`issue-requests/`) has failed ≥3 attempts **or** has been retrying for ≥30 min. An operator repo pause is not counted (the request waits on backoff and is never quarantined), and a write-back gate refusal is quarantined `.failed` on the first attempt, so neither reaches this report (#19400). Key is the request file name; message carries kind, attempts and age, diagnostics the last error (scrubbed). Clears when the request completes or is quarantined (`.failed`/`.bad`) | medium |
| `effect_ledger_op_stuck` | the mutation boundary refused a retry because the journaled external effect (issue create, PR open, …) has been `Unknown`/`Planned` for ≥30 min, or — for a kind with a longer unresolved TTL, i.e. `issue_create`, `issue_comment`, `label_mutation`, `review_submit` and `branch_update` — only once a refused retry finds it still unresolved past that 1h TTL (the expiry itself failed); inside the TTL the boundary expires it on its own and nothing is reported (#20100) — the caller keeps replaying the same logical op and it never resolves. Key is the op's logical ID; message carries kind, status and age, diagnostics the attempt count, repo and claim target. Clears when the op is applied, replayed as already-applied, reconciled, or — for those kinds — expired to NotApplied once a refused retry finds it unresolved past 1h (the caller's next attempt re-runs its own check, then writes; #17693, #22440, #27521) | medium |
| `agent_dir_setup_failed` | the harness failed to set up the per-agent sandbox directory structure — create XDG directories, restore or tighten directory permissions on interactive/inference home directories. Log-fed: keywords include `failed to create per-agent xdg dir`, `failed to restore per-agent dir mode`, `failed to restore interactive home mode`, `failed to tighten per-agent dir mode`, `failed to tighten interactive home mode`, `failed to restore inference home mode`, `failed to tighten inference home mode` (`crux/agent/manager.go`), repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `agent_pane_timeout` | the agent-readiness wait timed out and the harness dumped the tmux pane (`prompt timeout — dumping pane` / `pane content at timeout`, `crux/agent/manager.go`), and the startup kick dropped because the CLI never became ready or reached its input prompt (`startup kick dropped: …`, `crux/agent/manager_kick.go`, the same event as the pane dump). The CLI-never-ready drop has no pane dump of its own, so its line carries `backend` and a 15-line `pane_tail`, which become the report's diagnostics (#22178). The pane dump is logged at WARN at most once per agent every 10 minutes, so concurrent kicks timing out on one stuck agent count once (#19376). Log-fed: same ≥5-in-10-min repeat threshold and 20-min idle clear as the catch-all below; pane excerpts are scrubbed and bounded before storage | low |
| `agent_login_required` | the login scanner saw the agent CLI asking for `/login` (`login required detected`, `pkg/loginscan`) and paused the agent until an operator re-authenticates, or the watchdog's auth verdict for an agent went False (`watchdog: agent credential failure`, `crux/watchdog/reconciler.go`). Either way the agent's auth lapsed. The record carries `backend` (which provider to re-authenticate), `login_hint` (the CLI's login command) and `credential_valid`; re-login in the agent's tmux pane, then Resume. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout`. **Local-only:** never filed upstream. The scanner pauses only when the agent has no valid credential and sends the operator a "Login required" notification with the login command, and the watchdog raises a dashboard alert, so an upstream issue only gets triaged back to the spoke's owner (#19628, #20145). A tracker an older release opened retires through the ordinary recovery path | medium |
| `agent_login_restart_gave_up` | the token-restart heal exhausted its per-agent cap while the agent still sits at a login prompt (`giving up on token-triggered restart: the agent is still at a login prompt`, `crux/agent/manager_poll.go`). The WARN is latched to once per agent per episode (the give-up latch plus the 24h window, #17483), so the repeat threshold is crossed only when several agents gave up inside the window, all pointing at one shared credential the file-level probe accepts but the CLI's login prompt refutes; the diagnosis names the backend and the agents' home and, for Claude, the provider's last live verdict on the credential, and the WARN carries the login line the detector matched (`login_line`) and a bounded pane tail (`pane_tail`) so the report shows what the CLI printed (#23412). Unlike `agent_login_required` this IS filed upstream: the login detector defers to the heal exactly when the credential file looks valid, so nothing local pages the operator and the report is the alert. Remediation is a spoke owner's: sign in to the named backend and reset the affected agents' restart counts. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` (#22693) | medium |
| `pr_request_head_unpushed` | the pr-request watcher found the PR head branch missing on the remote (`head branch is not on the remote`): the agent's push failed, never ran, or went to another ref — the line's `checked` and `push_outcome` attributes say which. Logged once per request (retries stay at INFO), so the repeat threshold counts distinct unpushed requests, not one request's retries ([#16969](https://github.com/hivecommons/hive/issues/16969)). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `pr_request_head_invalid` | the pr-request watcher refused a PR request whose head can never open a PR: the literal `HEAD` of a detached checkout, an empty or malformed name, or a branch GitHub answered `422 head invalid` three times (`head is not a pushable branch, request rejected`). Terminal and logged once: the request is quarantined as `.rejected` and its `.result.json` names the reason. Fires on the first occurrence ([#18907](https://github.com/hivecommons/hive/issues/18907)). Log-fed | medium |
| `bead_fact_ingest_failed` | the knowledge system failed to ingest a bead fact from an agent (`failed to ingest bead fact`, `pkg/knowledge`), repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `feedback_issue_refresh_failed` | the dashboard's feedback-issue watcher failed to refresh or update a feedback issue (`feedback: issue refresh failed`, `pkg/dashboard`), repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `github_app_repo_not_covered` | the GitHub App recheck (`state=repo-not-covered`) found the installation does not include every configured repo — an operator configuration condition (tick the repos in the App's repository access), not a hive defect. Log-fed: same ≥5-in-10-min repeat gate and 20-minute idle clear as `agent_pane_timeout`. **Local-only:** never filed upstream; the dashboard already raises the repo-not-covered banner with the exact missing repos and the installation settings link, so filing one issue per affected hive only duplicated the same owner action (#14013, #14387, #14619, #17803, #19915, #22636, #23318). A tracker an older release opened retires through the ordinary recovery path | low |
| `github_app_alerts_permission_missing` | the sec-check scoped token mint was refused with Dependabot alerts read requested and retried without it. The App owner must grant Dependabot alerts read-only and re-accept it on the installation; the fallback token cannot read alerts. Log-fed: ≥5 warnings in 10 minutes, clears after 20 quiet minutes. See [GitHub App setup](github-app-setup.md#adding-a-permission-to-an-existing-app) | medium |
| `github_app_statuses_permission_missing` | GitHub answered the queue action's `prow/lgtm` commit-status write with 403 (`could not set the prow/lgtm commit status: the GitHub App lacks the statuses: write permission`, `pkg/github/client.go`), or the PR gate's backstop found `verify PR contents` missing on recent heads after the cutoff with the grant missing: the App installation has no Commit statuses write. The App is not granted it by default (#22015), so this is a configuration condition, not a defect: the hive logs which status paths run degraded once at boot (or, when the boot grant read could not tell, the first 403 once per run), skips the repository's later `prow/lgtm` writes for an hour (the `lgtm` label and a once-per-PR comment stand in), and logs the gate escalation once per repository per run. Only the 403 carries this wording — any other status failure (5xx, 422, transport) logs the neutral `could not set the prow/lgtm commit status` and is not this class. **Local-only:** never filed upstream (#22303) | medium |
| `hub_heartbeat_rejected_unprovisioned` | the hub answered the heartbeat 403 `hosted/saas hive IDs can only be created via provisioning` — it does not know this hive ID (deprovisioned, renamed or registry drift), so retrying cannot succeed. The hive backs off 10 minutes between probes; fix by provisioning or re-IDing the hive. Log-fed, fires on first sighting, 3-hour idle clear | medium |
| `github_app_not_installed` | a per-agent scoped-token mint was attempted while the GitHub App has no installation ID (`installation_id` 0): the App is not installed on the hive's org, or discovery never found it. An operator configuration condition — install the App or set `github.installation_id` — not a hive defect. Key is the agent name; cleared by the next successful mint. **Local-only:** never filed upstream; the dashboard shows it as the onboarding banner (#19614). The runtime logs the matching WARN once per agent instead of every supervisor tick (#14186) | medium |
| `forge_unreachable` | a per-agent scoped-token mint got no answer from the GitHub host (dial timeout, connection refused, context deadline — `isForgeTransportErr` in `crux/agent/manager_tokens.go`): egress from the pod to the forge is broken. Nothing about the App key or installation follows from it, so it is reported apart from `github_app_token_mint_failed` and clears that class if it was open. Key is the agent name; cleared by the next successful mint, and re-observed by every token refresh that still cannot reach the forge. Reportable only after it has stayed open for 1h (`forgeUnreachableSustained`), longer than the 40m refresh tick, so a single launch-time blip that the next refresh clears is not filed (#19403). A failed sandbox kick's clone-token mint deadline reports the same class keyed `forge_unreachable|repo|phase` (`crux/agent/manager_sandbox_selfreport.go`, #26710); that key has no clear site, so it idle-clears after 30 quiet minutes (`forgeUnreachableSandboxIdleClear`) instead — a single blip never ages into the 1h gate, while an outage that keeps failing kicks still files (#27365). Fix cluster egress, DNS or the proxy/`hostAliases` in front of the forge, not the App | medium |
| `ioscan_classifier_unavailable` | the ioscan model classifier failed closed (`ioscan classifier failed closed; text withheld`, `pkg/scheduler/ioscan_enforce.go`), withholding untrusted text, or a genuine backend error under `ioscan.classifier.fail_mode: open` passed text on unclassified (`ioscan classifier failed open; text passes on unclassified`). The HTTP model endpoint retries one transient failure (429, 500/502/503/504, or a connection dropped before a reply; not a timeout) before either fail mode applies, so a single gateway blip is neither withheld nor passed on unclassified. Under fail-open, a missing model endpoint instead logs `ioscan classifier not configured; semantic scan skipped (fail-open)`; semantic scanning is skipped and this operator configuration condition is not fleet-reported. A missing endpoint under fail-closed still withholds text and is reportable. The scheduler logs `ioscan fail-closed blocked kick` (`pkg/scheduler/templates.go`) or `ioscan fail-closed blocked held-PR coordination kick` (`pkg/scheduler/policy_overlays.go`), with the `classifier_error`, when it withholds a kick for the same reason, which maps to this class too. Under fail-closed, a kick withheld because the classifier's per-pass call limit or daily quota left its text unscored logs the same line, naming the limit as `classifier_error` and the setting to raise as `fix` (#23735). A kick withheld while the classifier is answering — untrusted text tripped the injection policy (a Critical finding or a classifier block verdict) — is the defense working as designed: it logs `ioscan fail-closed withheld kick on an injection finding` (or `... held-PR coordination kick on an injection finding`), stays in local logs and the audit trail, and is not fleet-reported ([#18459](https://github.com/hivecommons/hive/issues/18459)). The WARN is already deduped per failure by `warnOnce` (once per process), so it is reported on the first observation (`MinCount` 1) with the normal idle clear; this is a real degradation, not noise. Log-fed | medium |
| `github_credentials_rejected` | a GitHub API call answered `401 Bad credentials` (matched on the WARN's `error` attribute, whatever the call site's message, e.g. `failed to fetch issues`): the token this spoke uses was revoked, expired or is wrong. Replace the GitHub token or App credential on that spoke. Also a call refused with `403 This installation has been suspended` (matched on `error`, `err` or `detail`): the owner of the App installation has to unsuspend it in GitHub's installation settings (#27498). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout`, one key per cause for every call site. **Local-only:** never filed upstream, since only the operator can fix it (#20621) | medium |
| `github_fetch_transient` | a non-critical GitHub fetch failed and the feature degrades gracefully: one SHA's commit date (`channel commit date: fetch failed — the row will render without a timestamp`, `pkg/hub/channel_commit_date.go`), or the review-verdict relay's PR read (`review-request watcher: could not fetch PR to bind verdict head and body digest`, `pkg/github/review_verdict_relay.go`; the verdict is still recorded, it just loses the head SHA and body digest it would have bound), or the fork-pr automation sweep's open-PR listing timing out (`fork-pr automation sweep failed`, `pkg/github/automerge/automerge_sweep_loop.go`): the listing retries a transient transport failure twice with backoff before the pass gives up on the repo (hivecommons/hive#29269), so this fires only once the retries are spent. Typically a transient API error or an item GitHub no longer serves, not a hive defect. The WARN carries the underlying `error`, so the shared feed's filters apply first: a throttled 403/429 stays local, and a 401 files as `github_credentials_rejected`. A throttled 403/429 is treated as client-wide for the commit-date fetch: every commit-date fetch is parked until `Retry-After` / `X-RateLimit-Reset` elapses (10-minute fallback, capped at 1 hour) and a single WARN is logged per hour (`channel commit date: fetch throttled, pausing all commit-date fetches`, `warnGitHubFetchOnce`, key `commit-date:global`), so a rate limit or revoked token cannot trip this class; it covers only per-SHA non-throttle failures. Reported only when persistent: log-fed, same ≥5-in-10-min repeat threshold and idle clear as `agent_pane_timeout`. The sibling `SHA poll: commit message fetch non-200` has its own class, `sha_poll_commit_message_unavailable` | low |
| `label_provisioning_failed` | provisioning the issue stage labels on a repo failed (`issue stage labels: provisioning failed`, `pkg/github/issue_stage_labels.go`) — typically the App lacking label permission on that repo or a transient API error; diagnostics carry the repo and scrubbed error. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | low |
| `agent_cli_restart_loop` | the agent CLI crashed (bare shell) or sat on a consent screen and the harness restarted it before the kick (`agent CLI crashed or stuck on consent screen, restarting before kick`, `crux/agent/kick_cli_recovery_log.go`, called from `manager_kick.go` and `kick_async.go`), repeated ≥5 times in 10 min — a restart loop, not transient noise. The line carries `backend` and a 15-line `pane_tail` of the pane the check captured, which become the report's diagnostics, so the report shows why the CLI died (#22238). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `spek_stream_unavailable` | a Spektacular live meeting child (`spektacular meeting`, `pkg/spektacular/stream.go`) keeps exiting and is restarted with exponential backoff (`[spektacular] stream child exited; restarting`), or gave up after its restart cap (`[spektacular] stream child keeps exiting; giving up`). The restart line is a WARN at most once per backoff window and INFO otherwise. A spektacular release without the `meeting` command (before hivecommons/spektacular#126) is not this class: the stream probes `spektacular meeting --help` once per installed binary, logs one INFO and never starts or restarts the child, and the Meetings panel says notes and clarifying questions are off ([#18630](https://github.com/hivecommons/hive/issues/18630)). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | low |
| `copilot_cli_hung` | a Copilot agent showed none of the CLI's startup chrome (input prompt, help hint, login request) 180 s after launch, outside kick delivery, so the hang detector killed its session, ran bare `copilot` to capture the error and relaunched the agent (`copilot hung with no CLI prompt, running diagnostic`, `crux/agent/manager_poll.go`), or that diagnostic saw no output before its own deadline and relaunched anyway (`diagnostic: timed out waiting for copilot error output`, `crux/agent/manager_credentials.go`; the line carries the pane's `output_tail`). The key is the message, so ≥5 in 10 min counts every Copilot agent on the hive together: its Copilot agents keep failing to reach their prompt. Typical causes are a stale Copilot token the CLI hangs on (the diagnostic restores or clears it when it sees an auth error), a blocked network path to the Copilot API, or a CLI build whose startup screen the detector does not recognise (`cliReadyIndicators`, `crux/agent/pane_classify.go`). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `proxy_connect_dial_failed` | the hive proxy could not dial the upstream host of a CONNECT request (`proxy: CONNECT dial failed`, `crux/proxy/github_proxy_connect.go`) or of a Copilot usage-sniffed connection (`copilot sniff: upstream dial failed`, `crux/proxy/github_proxy_copilot.go`) — typically a refused or unreachable agent-requested host, repeated ≥5 times in 10 min. On the CONNECT path a name that does not resolve logs at Debug and is not counted, and CONNECT dial timeouts log one WARN per 5 min across all hosts, the rest at Debug (#22772, #26274), so a burst against one unreachable host, or against the several hosts one agent CLI dials, does not fire this class on its own. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `proxy_plain_forward_failed` | the proxy could not complete an agent's plain-HTTP upstream request (`proxy: plain HTTP forward failed`, `crux/proxy/github_proxy_connect.go`), returning HTTP 502. Check the requested host and logged error, including DNS and outbound connectivity (a host that does not resolve, NXDOMAIN, logs at Debug and does not feed this class, #22296); this differs from a destination refused by the proxy policy. Log-fed: ≥5 occurrences in 10 min, clears after 20 quiet minutes | medium |
| `proxy_tls_handshake_failed` | the hive proxy's TLS handshake with an inbound agent client failed (`proxy client tls handshake failed`, `transparent proxy tls handshake failed`, `copilot sniff: client tls handshake failed`, `crux/proxy/github_proxy_connect.go`, `crux/proxy/github_proxy_copilot.go`) — the warning's `tls_failure` field says which: `client_rejected_certificate` (the agent distrusts the proxy CA), `client_alert`, `record_integrity` (`bad record MAC`: keys or bytes differ between the agent and the proxy, not a CA problem), `not_tls` or `protocol`; repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `review_evidence_write_failed` | the github-client failed to write a review evidence bundle to persistent storage (`review evidence: could not write bundle`, `pkg/github`), repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `selfreport_cleared_comment_failed` | the fleet report publisher failed to post the "condition cleared" comment on a self-report issue (`fleet report: cleared comment failed`, `pkg/github`), repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `inference_caller_unidentified` | the inference translator refused a caller whose identity could not be established (`inference request from unidentified caller refused`, `crux/proxy/github_proxy_inference.go`). The request remains rejected with HTTP 401; this is distinct from backend credential failures. Check the per-agent UID map and socket attribution for the calling process; the log carries the remote address, method and path. Log-fed: ≥5 refusals in 10 min, clears after 20 quiet minutes | medium |
| `proxy_writer_unidentified` | the hive proxy could not attribute a GitHub write to an agent and blocked it as ADVISORY (`proxy: agent could not be identified`, `crux/proxy/github_proxy_mitm.go`). This is fail-closed by design on a deployment without per-agent UID isolation (for example OpenShift `restricted-v2`), so it is an operator signal, not a code defect: the log's `reason` attribute is one of `no_uid_map`, `shared_uid_mode`, `no_peer_port`, `port_not_in_socket_table` or `uid_not_in_map`, with `peer_uid` when the socket owner was resolved; `no_uid_map` usually means the container booted with no agents in `hive.yaml` (no `uid-map.json` is written, and the map is read only at startup), so the remedy is a restart once agents are configured (see `troubleshooting.md`). Routed as operator action, never as a fleet bug. The two deployment-shape reasons, `no_uid_map` and `shared_uid_mode`, stay in local logs and are never counted, since every write on such a hive fails the same way until the operator changes the deployment (#20496); the per-request reasons stay reportable. Log-fed: ≥5 occurrences in 10 min, clears after 20 quiet minutes | medium |
| `proxy_upstream_degraded` | the proxy's TLS dial to a GitHub-family host it inspects failed (`proxy upstream dial failed` and `transparent proxy upstream dial failed`, `crux/proxy/github_proxy_connect.go`): a timeout, refusal, DNS failure, TLS failure or reset, named by the log's `error_class` field next to `host` (#18867). A burst is an egress blip on that cluster and stays in the hive's logs (Error level) as its health signal; it is only reported once the failures persist: ≥5 occurrences with no quiet gap of 30 min lasting over 1 hour. Routed as operator action on that spoke, never as a fleet bug. This is a per-hive threshold; cross-hive aggregation is the hub's affected-hives listing on the report. Log-fed | medium |
| `inference_no_route` | the inference translator identified the calling agent but had no inference route for it (`inference no route`, `crux/proxy/github_proxy_inference.go`); the request is answered with HTTP 502. The log's `reason` attribute separates the two causes: `cleared` (a late request from a lingering pane process after the route was cleared on agent stop) and `never_set` (the agent runs on a backend that does not install a route but still has `ANTHROPIC_BASE_URL` pointed at the translator). Its job is to keep this WARN out of `unclassified_error_repeated`. Log-fed: ≥5 occurrences in 10 min, clears after 20 quiet minutes | medium |
| `inference_upstream_error` | a transport failure or non-2xx response from the configured inference backend (LiteLLM, vLLM/llm-d) on the Anthropic-to-OpenAI translator or MITM reroute path (`inference upstream error` / `inference upstream failed`), or a request the translator could not translate (`inference translate request failed`, logged at ERROR by `logTranslateFailure`), all in `crux/proxy/github_proxy_inference.go`, repeated ≥5 times in 10 min. Upstream 401s use `inference_backend_auth_failure` instead; 403s are not credential rejections. A 403 whose body is a non-JSON page from a load balancer or WAF in front of the gateway logs `inference request refused in front of the gateway` at WARN instead and is not counted here (an operator access-policy condition; see below). A request refused because the agent has neither an agent model nor a gateway `default_model` logs `inference model not configured; request refused` at WARN instead and is not counted here (a benign configuration condition; see below). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `proxy_plain_forward_refused` | the hive proxy refused a plain-HTTP forward to a non-globally-routable destination (`proxy: plain HTTP forward refused`, `crux/proxy/github_proxy_connect.go`): for example, a client tried to reach the Docker bridge gateway through the proxy. Log-fed: same ≥5-in-10-min repeat threshold and 20-minute idle clear as `agent_pane_timeout`. Operator diagnostics: fix the client's `NO_PROXY` or target address; the refusal is counted as a proxy violation. **Private refusals stay local:** a refusal with `class=private` is dropped at the log feed (`privateTunnelRefused`, `pkg/fleetreport/slogfeed/slogfeed.go`) and never filed upstream. The guard is the security boundary working as built, and a private host the operator wired up (an in-cluster MCP server, a private Prometheus) is reachable only by the operator's choice: a `NO_PROXY` entry for that host, or `HIVE_PROXY_ALLOW_PRIVATE_FORWARD=true` (#17940, #22499). Loopback refusals log at `DEBUG` and do not count as violations. The reportable classes are `link-local` (including cloud metadata), `carrier-grade NAT`, `multicast`, `unspecified` (including `0.0.0.0/8`), `benchmark`, `broadcast`, `reserved` and `documentation` | low |
| `proxy_tunnel_refused` | the hive proxy refused a CONNECT tunnel (`proxy: CONNECT refused`) or a transparent tunnel (`proxy: transparent tunnel refused`) to a non-globally-routable destination (`crux/proxy/github_proxy_connect.go`), for example an agent reaching a self-hosted forge on a private address. The refusal is an intended guard, not a defect: set `HIVE_PROXY_ALLOW_PRIVATE_FORWARD=true` to allow private destinations, or fix the client's `NO_PROXY`. Loopback refusals log at Debug and are not counted. Refusals of private addresses (`class=private`) are designed policy: they stay in local logs, still count as proxy violations, and are not self-reported ([#21308](https://github.com/hivecommons/hive/issues/21308)). Log-fed: same >=5-in-10-min repeat threshold and 20-minute idle clear as `agent_pane_timeout`; the refusal is counted as a proxy violation | low |
| `terminal_proxy_unreachable` | the dashboard's `/terminal` reverse proxy could not reach ttyd at all — a refused loopback connection (`dial tcp 127.0.0.1:7681: connect: connection refused`) or, in socket mode, a missing `/var/run/hive/ttyd.sock` (`dashboard/terminal_proxy.go`). The browser still gets the Node proxy's 502 "Terminal unavailable", and the entrypoint's respawn loop retries ttyd every 5s, so this is the terminal backend being down on that spoke rather than a dashboard fault: check the entrypoint's `ttyd exited (rc=…) respawning` line, and in socket mode that the socket directory exists, is owned by the hive uid and is 0700. Log-fed: same ≥5-in-10-min repeat threshold and idle clear as `agent_pane_timeout` ([#24093](https://github.com/hivecommons/hive/issues/24093)) | low |
| `sha_poll_commit_message_unavailable` | the SHA poller's commit-message fetch got a non-200 from GitHub (`SHA poll: commit message fetch non-200`, `pkg/hub/saas_sha_poller.go`). The poller keeps serving the SHA without a message. A throttled 403/429 is treated as client-wide: every SHA is parked until `Retry-After` / `X-RateLimit-Reset` elapses and a single WARN is logged per hour per status (`warnGitHubFetchOnce`, key `sha-msg:throttled:<status>`), so a rate limit or revoked token cannot trip this class. Other statuses (e.g. 404 for a force-pushed-away commit) back off per SHA and are deduped to once per hour per (SHA, status), so one stuck commit logs one line; the class is reported only when ≥5 distinct SHA/status pairs fail within 10 min (many branches whose commits GitHub no longer serves). Its main job is keeping the residual WARN out of `unclassified_error_repeated`. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | low |
| `agent_lifecycle_repeated` | known agent-lifecycle log lines (`failed to send kick`, `agent CLI crashed (bare shell detected)`, `tmux kill-session before restart failed`, `agent tmux session missing`) repeated ≥5 times in 10 min. `agent tmux session missing` is logged at ERROR once per death; later eval ticks that find the same session still gone log at Debug, so the count is of deaths, not ticks (#28059). The observe-mode watchdog verdict `would restart dead agent` is logged at Info (#24872): the feed keys it by message alone, so one line per idle agent added up across the fleet, and its audit entry is the record. A `failed to send kick` whose error is the input-prompt wait giving up (`CLI did not reach input prompt`, `pane not at a ready input prompt`) stays in local logs only and is never counted (`expectedKickPromptNotReady`, `pkg/fleetreport/slogfeed/slogfeed.go`): crux/agent owns that condition end to end — the busy-undeliverable tracker counts each kick, the busy-no-activity stall restarts the wedged CLI, and only kicks still failing after the restart self-report as `kick_failed_repeatedly` — so the generic feed would otherwise file a second, ungated issue while that recovery is still working ([#28545](https://github.com/hivecommons/hive/issues/28545)). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout`; replaces the catch-all `unclassified_error_repeated` for these lines | low |
| `tmux_session_check_failed` | the agent's tmux session `has-session` check failed (`tmux has-session failed`, `crux/agent/manager.go`) — the check itself could not run (the host could not start a process, or tmux refused the socket), so whether the session exists is unknown; a session tmux says is gone is not counted here. The agent is left alone, and recovery is tried once the check has failed for 10 minutes ([#28115](https://github.com/hivecommons/hive/issues/28115)). Repeated ≥5 times in 10 min. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | medium |
| `agent_github_api_cap_reached` | an agent exhausted its per-agent GitHub API hourly budget (`agent GitHub API hourly cap reached`, `crux/proxy/agent_github_budget.go`; fields `agent`, `count`, `cap`, `retry_after`). The proxy throttles further calls until the window resets, so this reports sustained polling by one agent rather than an unknown error. Log-fed | medium |
| `transcript_scan_slow` | a Copilot transcript activity scan took longer than its interval (`transcript activity scan outlived its interval`, `crux/agent/busy_visibility.go`) — agent liveness reads may lag. The WARN itself is debounced at the source (`transcriptScanPace`, `crux/agent/transcript_scan_pace.go`): it fires once per slow episode, only after 3 consecutive passes outlive the interval, and re-arms only after a pass finishes under 80% of the interval, so one sustained overrun logs one line and never trips this class; it is reported only when ≥5 distinct slow→fast→slow episodes occur within 10 min. Log-fed: same ≥5-in-10-min repeat threshold and 20-minute idle clear as `agent_pane_timeout`. Operator diagnostics: check the agent's transcript/session volume; it is bounded by concurrency, so repeated episodes indicate slow disk or very large session directories | low |
| `kick_freshness_withheld` | a kick was withheld because every issue/PR ref failed the pre-kick freshness check (`kick withheld: every ref failed the freshness check`, `cmd/hive/kick_freshness.go`). A ref whose confirming read errored is not a ref that failed the check: the read is retried once, then the ref is kept with its freshness recorded as unknown and the kick is still sent (`kick ref unreadable: freshness unknown, kick allowed` names the ref at WARN), so a read error never withholds the kick or files this class ([#23871](https://github.com/hivecommons/hive/issues/23871)). The kick is retried on the next cycle; diagnostics count stale snapshots, closed items and deferred reads for the last withheld kick, without including refs or raw errors. The summary logs at INFO because only those known refusals can now empty a message, so current hives no longer emit this class; it stays registered for hives on older releases and for existing trackers. See local per-ref logs for details. Deferred API-budget refusals, refs in a stale repo and refs the re-read found closed or merged log at INFO, so a kick withheld only by those never trips it; a stale repo is logged at WARN where it is produced (`forgestate: repo cache is stale; serving last-good items (marked stale)`, `GitHub refused repo enumeration transiently; serving last-good snapshot for this repo (marked stale)`, both in `pkg/github/client.go`). The forgestate WARN stays reportable; the enumeration last-good WARN stays in local logs only and is never self-reported, since the client has already handled the transient failure and re-enumerates the repo next pass ([#20853](https://github.com/hivecommons/hive/issues/20853)). Its main job is keeping the residual WARN out of `unclassified_error_repeated`. Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | low |
| `open_pr_guard_label_failed` | the pre-dispatch open-PR guard refused a claim but could not put `has-open-pr` on the issue (`open-PR guard: could not label issue` / `could not ensure label`, `pkg/github/open_pr_links.go`). The label is a tracker signal only: the claim is refused either way. Each issue is retried at most once per 15 minutes after a transient failure (timeout, rate limit, 5xx); a refusal (403/404/410/422: no write access, issue gone or locked) is remembered for 6 hours and logs at INFO, so it never feeds this class. Log-fed: ≥5 WARNs in 10 minutes (hivecommons/hive#18589) | low |
| `open_pr_guard_listing_failed` | the pre-dispatch open-PR guard could not list a repo's open PRs (`open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone`, `pkg/github/open_pr_links.go`) and failed open: the claim proceeds on the ledger-backed guards, so a flaky listing must not stall the hive. A transient failure (connection reset mid-read, 5xx) is retried twice with backoff before the guard gives up, so one dropped connection admits nothing (hivecommons/hive#24857); a quota refusal is not retried. The cause is the logged `error` — most often a transport timeout to `api.github.com`, which the shared feed's i/o-timeout and rate-limit exclusions leave alone; a no-answer failure may instead belong to the network/forge. One failed listing is replayed from the per-repo failure cache for 60 s, so a claim surge on the same repo logs one WARN. Its main job is keeping this fail-open WARN out of `unclassified_error_repeated` (hivecommons/hive#22044). A suspended App installation is not a listing defect: it files as `github_credentials_rejected` like every other call site (hivecommons/hive#28949). Log-fed: same ≥5-in-10-min repeat threshold and 20-minute idle clear as `agent_pane_timeout` | low |
| `models_endpoint_empty` | the dashboard's inference model discovery (`/api/inference/{backend}/models`) found no models from any configured endpoint (`no models found from any endpoint`, `pkg/dashboard/api_models.go`) and fell back to the static aliases, flagged unverified in the UI. The source logs it at WARN once per backend per hour (DEBUG on repeats, re-armed when discovery succeeds), so this fires only when the condition flaps ≥5 times in 10 min (gateway key rejected, endpoint down). Log-fed: same repeat threshold and idle clear as `agent_pane_timeout` | low |
| `unclassified_error_repeated` | **generic catch-all**: the same WARN/ERROR log line (numbers, hashes, paths and quoted strings collapsed) repeated ≥5 times in 10 min. Fed by a `slog.Handler` tee (`pkg/fleetreport/slogfeed`) on the hive's root logger, so a repeating defect is noticed even with no hook site. Skips benign lines (read/keepalive i/o timeouts, WARN/ERROR lines whose `error` is a GitHub rate-limit refusal or a 502/503/504 gateway failure from GitHub, Gitea, Forgejo or GitLab — the caller retries next tick, context cancellation, the permissions watcher's `fixed …` self-healing lines) and any message that already matches another class's keywords. Also skips the merge-eligibility sweep's `no push-capable agent for base repair; leaving the conflict to a person` WARN (`cmd/hive/merge_eligibility.go`): it is a handled outcome logged once per PR head, the row is left for a person and the escalation sweep labels it, so several distinct PRs logging it once each is not a hive defect; it stays in local logs only ([#20874](https://github.com/hivecommons/hive/issues/20874)). Likewise the mutation boundary's `external mutation unresolved past TTL; expired to not-applied so a retry may proceed` WARN (`pkg/convergence/mutation/boundary.go`): it records a completed recovery, logged once per item, so one GitHub outage over several PRs is not a hive defect; `expiring unresolved external mutation failed` stays reportable ([#27674](https://github.com/hivecommons/hive/issues/27674)). Clears automatically after 20 quiet minutes (2× the window), so a "cleared" comment follows once the symptom stops | low |

The cancellation exclusion includes structured `error` attributes, including
logger-bound attributes: typed errors wrapping `context.Canceled`, exact
`context canceled` strings, and strings ending in `: context canceled`.
Warnings remain in local logs; deadlines and other errors remain reportable,
including when another `error` attribute accompanies a cancellation.

When a client hand-over or shutdown cancels an in-flight contributor-lane
automerge pass, the pass stops without warning or stage reconciliation. Other
contributor sweep failures remain reportable.

The GitHub rate-limit exclusion also covers the local REST reserve guard:
when optional issue activity or CI trail fetches are shed below the reserve,
their warnings remain in local logs but do not create repeated-error reports.
Issue activity keeps its last rollup and is retried by the collector.

Canceled maintainer-edit access reads during an in-place adoption sweep stay in
local logs without triggering the catch-all; adoption is preserved and the
read is retried on the next sweep. Other access-read errors remain reportable.

Callers that fail closed on a GitHub HTTP 500 from the combined-status
endpoint — the merge-eligible lane gate, the trusted-author and contributor-lane
automerge sweeps, and the stage-label check digest — also stay in the logs
without triggering the catch-all (`failClosedStatus500`, `pkg/fleetreport/slogfeed`).
The PR is retried next tick; other errors on those log lines and HTTP 500s
elsewhere remain reportable.

The queued, self-authored, trusted-author and contributor-lane automerge sweeps
also skip reporting when `reason=base-refresh:merge-guard` accompanies
`destination merge already in progress` (`automergeMergeGuardSkip`,
`pkg/fleetreport/slogfeed/slogfeed.go`, hivecommons/hive#17400). This is expected
contention with an in-flight destination merge, retried next tick. The warning
stays in local logs; other skip reasons and errors remain reportable.

The generic feed also skips the exact `review pending expired` message: it
records the review planner's bounded retry, and a burst across unrelated PRs
must not become a repeated-error report. The original expiry log and its
diagnostics remain available. `review dispatch exhausted; holding PR for a
human` still qualifies for reporting when repeated.

It also skips the constant `policies: seeded policy differs from the
embedded default with no seed record…` warning (`ReconcileSeededDefaults`,
`pkg/policies/seed_reconcile.go`, hivecommons/hive#13825): a hive whose
policy directory predates the seed-manifest tracking added in
hivecommons/hive#9428 has every embedded template diverge on its first
post-upgrade reconcile — up to one WARN per template in the same boot — and
a burst across unrelated templates is not a repeated runtime defect
(hivecommons/hive#14005). The per-template warning stays in the container
log, already deduped per path per process.

It also skips `copilot CLI substituted the configured model`
(`logCopilotModelFallback`, `src/crux/agent/manager_poll.go`): each copilot
agent warns once per (requested, running) model tuple (hivecommons/hive#13659)
and shows the substitution on its dashboard `LastError`, so a hive whose
copilot agents share one model id the account's Copilot CLI rejects emits one
WARN per agent in the same boot. That is an operator configuration condition —
change the agents' model — not a repeated runtime defect
(hivecommons/hive#14020).

It also skips `inference model not configured; request refused`
(`logTranslateFailure`, `src/crux/proxy/github_proxy_inference.go`): the
inference translator refuses every request from an agent that has neither an
agent model nor a gateway `default_model`, and names that remedy on the
agent's dashboard `LastError`. That is an operator configuration condition —
select a model or set the gateway default in Model Gateways — not an
`inference_upstream_error` (hivecommons/hive#16170). Other translation
failures still log `inference translate request failed` at ERROR and stay
under `inference_upstream_error`.

It also skips `inference request refused in front of the gateway`
(`recordInferenceResponseError`,
`src/crux/proxy/github_proxy_inference_response.go`): an upstream 403 whose
body is a non-JSON page (an AWS ELB, nginx or WAF `403 Forbidden` HTML) came
from something in front of the inference gateway, so the request never reached
it. The agent's dashboard `LastError` names the upstream URL and its `Server`
header; allowing the spoke through that access policy is an operator action,
not an `inference_upstream_error` (hivecommons/hive#21139). An empty or JSON
403 still logs `inference upstream error`.

It also skips `inference agent answered kick with prose only, sending action nudge`
(`src/crux/agent/manager_kick.go`): the prose-only watchdog sends at most one
action nudge per kick and counts it in the agent's `ActionNudges`, so the WARN
records a recovery action, not its failure. Repeating this notice across kicks
is not a repeated runtime defect (hivecommons/hive#16795). The WARN and its
`minutes_since_kick` / `total_action_nudges` fields stay in local logs; actual
nudge-delivery failures remain eligible for reporting when repeated.

It also skips `stage transition suppressed by dampener` (`stageDampenerSuppression`, `pkg/fleetreport/slogfeed/slogfeed.go`): the stage-label store suppresses flapping transitions during its dampener hold window (hivecommons/hive#17103). That is the dampener working as designed, not a runtime error. The same function skips `stage flap suppressed` (`suppressStageFlap`, `pkg/stageengine/writer.go`): the stage engine refuses a same-head, same-evidence reversal of its last label write inside its flap window (hivecommons/hive#17142).

It also skips the hub's WARN `hub tunnel request failed` when its `reason` is
`tunnel_offline` or `gate_rejected` (`hubTunnelExpectedFailure`,
`pkg/fleetreport/slogfeed/slogfeed.go`; emitted by `pkg/hub/tunnel.go`): an
owner's hive being off, or a request its dashboard host's gate refuses, is not a
hub defect (hivecommons/hive#28070). The WARN stays in local logs and is counted
as `hub.tunnel.failures`; `tunnel_unreachable` remains reportable.

It also skips the exact WARN `signed-commit reconciler: skipped; the PR keeps an
unsigned commit` (`signedCommitOwnershipSkip`, `pkg/fleetreport/slogfeed/slogfeed.go`;
emitted by `pkg/github/pr_signed_reconcile.go`): the signed-commit reconciler
deliberately refuses to rewrite a merge commit or a commit authored or committed
by anyone other than a hive agent, and records the remedy on the PR
(`noteSignedSkip`). Repeated refusals are the ownership guard working as
designed, not a repeated runtime defect (hivecommons/hive#17924). The WARN and
its `reason` stay in local logs; other reconciler failures and the same message
at ERROR remain reportable.

The same reconciler logs a failed read (listing open PRs, a PR's commits or its
comments) at INFO, not WARN, when the failure is transient: a transport
timeout, a deadline, a rate limit, a 5xx or a shutdown cancellation
(`logSignedReadFailure`, `pkg/github/pr_signed_reconcile.go`). Every such read
is retried on the next pass a minute later, so one slow GitHub minute across a
few active repos is network weather, not a repeated runtime defect
(hivecommons/hive#18243). A 401, 403, 404 or malformed response stays a WARN.

It also skips the exact WARN `proxy request blocked` (`recordViolation`,
`src/crux/proxy/github_proxy_violations.go`): the GitHub proxy refusing a
request that the agent's mode, write-surface or issue-shape policy forbids is
sandbox enforcement working as designed. The agent receives a denial body,
the refusal is counted per agent and audited, and the WARN already fires only
once per distinct (agent, method, path), so one agent trying a handful of
forbidden endpoints is not a repeated runtime defect
(hivecommons/hive#18230). The WARN and its `agent` / `method` / `path` stay in
local logs; proxy dial, certificate and TLS failures remain reportable.

It also skips the exact WARNs `provider quota exhausted: withholding agent
kicks`, `provider spending limit: withholding agent kicks` and `provider
spending limit: withholding all but the probe kick` (`runEvalCycle`,
`src/cmd/hive/main_eval_cycle.go`): withholding kicks from an agent whose
provider quota is exhausted (hivecommons/hive#18112) or while the spending
limit is clipped (#15809) is backpressure working as designed. The notice
repeats every eval cycle until the quota resets and a probe kick clears the
hold, so a long hold crossed the repeat threshold on its own
(hivecommons/hive#18239). The WARNs and their `withheld` / `probe` fields stay
in local logs; failures to gate, probe or deliver kicks remain reportable.

It skips the exact WARN `open hive PR backpressure: withholding agent kicks`
(`runEvalCycle`, `src/cmd/hive/main_eval_cycle.go`) too: while the open
hive-authored PR count is at `governor.max_open_hive_prs`, the open-PR gate
withholds the filing agents' cadence kicks (hivecommons/hive#21371). The
notice repeats every eval cycle until merges bring the count under the limit,
so a long hold crossed the repeat threshold on its own
(hivecommons/hive#22724). The WARN and its `open_prs` / `limit` / `withheld`
fields stay in local logs.

It also skips the exact WARN `pr-gate: event dropped, too many in flight; a
later event or sweep covers it` (`prGateDrops.log`,
`src/pkg/dashboard/api_pr_gate.go`): when a burst of `pull_request`
deliveries (a dependabot batch) exhausts the PR-gate observer's bounded
in-flight slots, the gate drops the extra events and a later delivery or the
gate sweep re-evaluates the same PR, so the drop is backpressure working as
designed. The warning is already rate-limited to one per minute with the
suppressed count attached (hivecommons/hive#21951), but a sustained burst
still crossed the repeat threshold on its own (hivecommons/hive#26187). The
WARN and its `repo` / `number` / `suppressed` fields stay in local logs;
gate status-post and canary failures remain reportable.

It also skips the exact WARN `agent busy with no deliverable kick visibility
condition` (`refreshBusyVisibilityLocked`, `src/crux/agent/busy_visibility.go`):
the visibility-only busy condition logs once per agent per episode to surface
`busy-no-activity` or `busy-over-ceiling` to local logs and the dashboard before
`busyNoActivityStall` restarts the pane (hivecommons/hive#12787, sibling of
hivecommons/hive#15313). Because `slogfeed` keys `unclassified_error_repeated`
on the message alone without the `agent` attribute, multiple agents entering
the condition within 10 minutes crossed the repeat threshold
(hivecommons/hive#29339). The WARN and its `agent` / `condition` fields stay in
local logs; kicks that keep failing after a restart remain reportable under
`kick_failed_repeatedly`.

The re-engagement, review-feedback and analysis fact-check sweeps (`deliverReEngagement` in `src/cmd/hive/main_sweeps.go`, `reviewFeedbackSweep` in `src/cmd/hive/review_feedback_wire.go`, and `factCheckSweep` in `src/cmd/hive/factcheck_wire.go`) log their `kick undeliverable` lines at INFO rather than WARN when the cause is `shared session pool is busy` or `crux.ErrAgentBusy` (`agent turn in progress`): a busy agent mid-turn or a saturated shared CLI session pool refusing another session is expected backpressure. The kick is retried on a later sweep without spending retry/repair budget (and `reviewFeedbackSweep` defers further PRs for that same agent until the next pass), so a burst across PRs is not filed as `agent_pane_timeout` (hivecommons/hive#15350, hivecommons/hive#23575). Other undeliverable-kick causes stay at WARN and remain reportable.

Deferred to follow-ups (defined, not yet wired): `upgrade_stalled`,
`data_disk_pressure`, `github_app_token_mint_failed`,
`unexpected_http_5xx_from_hub`.

The queue-health classes exist because of a real incident: eleven
placeholder request files (`repo: "owner/repo"`, title `t`, body `b`) sat in
the relay queue and were retried for six hours — 175 identical warnings
sharing one effect-ledger op stuck in `Unknown` — while the allow-list,
having no hook for the watcher, reported nothing. The generic feed catches
the *shape* of that failure (one message, many repeats) for any component;
the two explicit classes name the queues an operator actually has to drain.

Each report attaches the class, severity, count and window, the normalised
message (numbers, hashes, paths and quoted strings replaced by placeholders)
and a redacted diagnostics excerpt inside `<details>`. Secrets are never
collected; the diagnostics go through the same scrubber as the other
triggers.


### `observation`

Nous detector findings use the `observation` self-report class and the
`hive-observation` label. The body contains only hive metadata (hive id/slug,
project organization, ACMM level, hive version, and `cluster_id`) plus
aggregate evidence and a JSON daily series suitable for a sparkline. Watched
repository names, issue numbers, and file paths are not part of this report.

Observation reports never use the spoke's GitHub client. A hub-managed spoke
posts them to `POST /api/selfreport/ingest`; the hub forces the destination to
`hivecommons/hive`, adds the configured needs-decision label, and searches the
open issue body for the detector fingerprint before creating or commenting.

## Exactly what leaves the hive

Each report — `acmm-shortfall` and `runtime-error` alike, since
[#13470](https://github.com/hivecommons/hive/issues/13470) — carries:

| Field | Value |
|---|---|
| hive | the hub-assigned hive id on a hub-managed spoke; the anonymous instance digest otherwise |
| hive name, spoke | hub-managed spokes only (hivecommons/hive#13211): the hive's display name and a markdown link (name → dashboard URL) — see [Which hive](#which-hive); `—` when unknown |
| anonymous instance | first **16 hex characters of the SHA-256** of your hive ID |
| owner(s) | the GitHub login(s) of the hive's owner(s) — `dashboard.authorized_users` entries with the owner role plus the device-flow operator — as `@login`; `(anonymous)` when `include_owners: false` |
| hive version, commit | build stamp, short commit |
| mode | the hive's mode |
| ACMM level | e.g. `L3` |
| unmet criterion | name and key (`acmm-shortfall` only; also repeated in the `## ACMM shortfall` section) |
| component, agent, lane | which part of the hive produced the evidence |
| error class | the classified error, not the raw message |
| count + window | how many occurrences, over what window |
| detected periodicity | if the failures look periodic |
| repos, owners | the `owner/repo` names this hive watches (`project.repos`) and the distinct owners derived from them, as `N: a/b, c/d` — see [Repositories and repo owners](#repositories-and-repo-owners) |
| repo, ref | `runtime-error` only: the item the error was scoped to, when the class carries one (today `advisory_post_failed` → the digest's repo); `—` otherwise |
| self-recovered | `no` on a report, `yes` on a recovery |

Alongside the rendered body, each report — and the hub relay request to
`POST /api/selfreport/ingest` — carries a structured `hive_state` block: the
hive's 24 h / 7 d state trends from `pkg/hivestate` (median/p90 queue depth
for issues, PRs and held items, SLA-violation rate, agent idle ratio,
kicks/day, tokens/day; see
[Hive state time series](experiment-lab.md#hive-state-time-series)). It contains
only aggregate counts and rates — no agent names, issue numbers, or repository
content — and is kept out of the body, so moving trends never make an open
report look changed. It is omitted when the hive has no snapshot in the last
7 days.

Every report carries the same label set: `fleet-report`, `hive/selfreport`,
`origin/selfreport`, `kind/bug`, `needs-triage`, `severity:…`, `trigger:…`,
plus `class:…` for runtime errors and `criterion:…` for shortfalls. The
per-instance `component:…`/`version:…`/`instance:…` labels are gone — the
report repo rejected them and the retry used to drop *every* label
(hivecommons/hive#13465 landed with none). If GitHub rejects a label set the
hub relay retries with the core five, then with `hive/selfreport` alone, never
with none. A report for `hivecommons/hive` is written with the App installation
of a hive in that organization when one is registered, because GitHub silently
drops the labels of an issue opened by an installation that does not cover the
repository. Observation issues additionally carry `hive-observation` and
`observation:<kind>`.

### What it does not send

- A hive that is not hub-managed sends only an anonymous instance digest;
  the raw hive id, name and spoke URL never leave it.
- Observation reports use the hub-provided hive id/slug and project
  organization metadata required for maintainer triage, but never send watched
  repository names, issue numbers, or file paths.
- **No raw log lines, error messages, or repository content.** Evidence is
  reduced to a classified error *class*, a component, and counts.
- Titles and bodies are passed through `logscrub` before leaving the hive,
  which redacts credential-shaped substrings (GitHub tokens, AWS access keys,
  bearer tokens, JWTs, private-key blocks). This is a backstop, not the primary
  protection — the report is built from structured fields, not from free text.

## Deduplication, comments, and recovery

Every report gets a deterministic **fingerprint**. A `runtime-error`
fingerprint is a SHA-256 over the error class and the normalised message
(numbers, hashes, paths and quoted strings collapsed) — it names the defect,
not the build, so the same fault on every version and every hive produces
the same fingerprint and a close by a maintainer keeps suppressing it across
the daily channel rollout (#14256 was the case where a per-version
fingerprint produced one new issue per build). An ACMM shortfall
fingerprint covers the class, component, version and criterion key.

Before filing, the hive searches upstream for an existing issue carrying that
fingerprint:

- **Found** → it adds a comment and a 👍 reaction instead of opening a
  duplicate. The reaction is how "N hives see this" gets counted.
- **Not found** → it opens one issue.

- **Found** → the hive adds itself the way a self-report does (#13470): its
  `Also seen on …` section in the poster's single seen-log comment (not a
  re-post of the whole body, and not a new comment per join), the
  `hive/selfreport` label, and its line in the `Affected hives` block below.

For `runtime-error` reports the hive goes further and **joins first**. If no
fingerprint match exists it looks for an open issue labelled
`hive/selfreport` for the same class, then for a human-filed issue whose
title or body mentions the class keywords (for example "restart storm",
"model discovery degraded", "LiteLLM 401"). The catch-all
`unclassified_error_repeated` class says nothing about the defect, so its
class search is additionally scoped to the leading words of the message in
the title; with no usable message it does not join by class at all. When
any of those matches, the hive adds itself to that issue instead of opening
a new one:

- one `Also seen on **<hive>** (v<version>, <cluster>) at <time>` section,
  carrying a `<!-- hive:selfreport-seen hive=<slug> fp=… -->` marker and its
  diagnostics excerpt, inside a single `<!-- hive:selfreport-seen-log -->`
  comment per poster (the hub relay, or a spoke filing directly) on that
  issue. The first join creates the comment; later joins edit it in place
  (newest section first, one section per hive, capped at 25). Edits do not
  notify watchers, so a later sighting does not ping the issue; the
  `Affected hives` block below still counts every sighting. Still at most
  once per hive per 24h;
- the `hive/selfreport` and `origin/selfreport` labels (the per-hive `hive/<slug>` label is retired, #12539; `hive/selfreport` is deprecated in favour of the `origin/selfreport` provenance label and is kept only so existing filters and the joiner's `label:hive/selfreport` search keep working);
- a bump to the `Affected hives (N)` block in the issue body, edited
  idempotently between `<!-- hive:selfreport-affected -->` markers: the
  joining hive gets (or updates) its own line naming its owner(s), and its
  repos are merged into the block's `Affected repos (N)` /
  `Affected repo owners (N)` union (below).

### Who is affected

So a maintainer can tell **who** is affected and ping them — not just which
namespace-style hive name — every hive renders on its own line of the
affected block (hivecommons/hive#12529 follow-up):

```
<!-- hive:selfreport-affected -->
**Affected hives (2):**
- hosted-aslom (instance b04ca59b7312017e) — owner(s): @alice, @bob — seen 3, last 2026-10-17T11:00:00Z
- hosted-oke-11-r05x — owner(s): (anonymous) — seen 1, last 2026-10-16T19:56:47Z
seen_count: 4
<!-- /hive:selfreport-affected -->
```

- `owner(s)` are the GitHub logins the spoke knows for its owner:
  `dashboard.authorized_users` entries holding the owner role (the first
  entry without an explicit role, plus any `:owner` entry) and the operator
  who completed the device flow (`/data/gh-user-token`). They travel in the
  report as an explicit `owners` field; non-GitHub identities (`ibmid:…`)
  and anything that is not a plausible login are dropped before they leave
  the hive. `unknown` means the hive sent none (a pre-owners spoke).
- `seen N, last <time>` are per hive; `seen_count` stays the total.
- **Privacy.** `governor.fleet_report.include_owners: false` (default
  `true`) renders `(anonymous)` in both the evidence table and the hive's
  line, sends no logins, and a later report never re-attaches them.
- When a spoke that predates the field relays through the hub, the hub
  fills the line from its own record of the hive owner (unless the spoke
  opted out). Existing issues with the older inline
  `**Affected hives (1):** <hive>` list are upgraded to the per-hive form on
  the hive's next join, so an old issue gains the owner on the next sweep.

### Which hive

So a maintainer can tell **which** hive a report came from — and open it —
without translating a hub id through the hives listing, every report
carries the hive's display name and dashboard URL
(hivecommons/hive#13211), both in the evidence table:

```
| hive | hosted-available-oke-260812-0nzc-available-ok-ba44 |
| hive name | kellya |
| spoke | [kellya](https://kellya.hive.hivecommons.dev) |
```

and on the hive's affected-block line, as `<name> (<hive id>)` plus
an `open` link cell:

```
- kellya (hosted-available-oke-260812-0nzc-available-ok-ba44) (instance 2e281aad9b0e1e15) — [open](https://kellya.hive.hivecommons.dev) — owner(s): @clubanderson — seen 1, last 2026-10-20T16:53:31Z
```

- **Where they come from.** The spoke sends its own view (`project.name`,
  and `dashboard.public_url` else the hub-delivered `hub.dashboard_url`) as
  explicit `hive_name` / `spoke_url` fields. When the report goes through
  the hub relay, the hub overlays what its hives listing shows — the
  operator-set `project_name` (renames land on the hub, not the spoke) and
  the validated vanity URL — and fills both for a spoke that predates the
  fields, falling back to the org or primary repo for the name and to the
  heartbeat-reported dashboard URL, then the placeholder host, for the
  link. A later join refreshes the line, so a renamed hive shows its new
  name on the next report.
- **Privacy.** Both fields leave the hive only when it is hub-managed — the
  same condition under which the hive id (rather than the anonymous digest)
  is named today. A hub-less hive stays anonymous: the rows render `—`, the
  affected line is unchanged, and nothing beyond the name and URL is added.
  Names are reduced to a single line without markdown structure before they
  leave; URLs must be absolute `http(s)` URLs and lose any credentials,
  query or fragment.
- **Older issues and spokes.** A report without the fields renders exactly
  as before (`| hive name | — |`, `| spoke | — |`, the pre-existing bullet
  form); the hub completes the hive's line and rows when it files or joins
  on the spoke's behalf.

### Repositories and repo owners

So a maintainer can tell whether a fleet issue is confined to one project or
one org, every report names the repositories the reporting hive
serves (hivecommons/hive#12338). The evidence table carries the hive's own
view; the affected block carries the union across every hive that has
reported, re-derived idempotently on each join:

```
<!-- hive:selfreport-affected -->
**Affected hives (2):**
- hosted-aslom (instance b04ca59b7312017e) — owner(s): @alice — seen 2, last 2026-10-17T11:00:00Z
- hosted-available-oke-11-placeholder-r05x — owner(s): @carol — seen 1, last 2026-10-16T19:56:47Z
**Affected repos (3):** acme/widgets, hivecommons/hive, hivecommons/pluk
**Affected repo owners (2):** acme, hivecommons
seen_count: 3
<!-- /hive:selfreport-affected -->
```

- `Affected repos` is the sorted union of every reporting hive's watched repos
  plus any triggering `repo`; `Affected repo owners` (the orgs/users owning
  those repos — distinct from the per-hive `owner(s)` logins above) is
  always re-derived from it, never parsed back. A hive that re-reports with nothing new leaves the body
  untouched; a known hive bringing a new repo edits only the block.
- Repo names are validated to exactly `owner/name` (lower-cased, GitHub-safe
  characters) before they leave the hive; anything else is dropped.
- **None of this enters the fingerprint.** The fingerprint stays class +
  normalised message + version, so two hives watching different repos still
  dedupe onto one issue.
- The lines are omitted entirely (and the table cells render `—`) when no
  reporting hive contributed repos, so pre-#12338 hives and opted-out hives
  produce exactly the block they always did.

**Privacy.** The report repo is public and `hive.yaml` does not record
whether a watched repo is private, so the hive cannot filter private repos
for you. `governor.fleet_report.include_repos` (default `true`; Settings →
Governor → "Self-Reported Issues" → "Name the watched repositories in
self-reports") turns the whole feature off for a hive whose `project.repos`
include private repositories: the table shows `—`, the report carries no
repos, and the hive's joins never add to the union. The hub relay forwards
the body as built, so the switch governs relayed reports too.

A new issue is opened only when nothing matches. Rate limits apply to **new**
filings only: at most `max_per_day` per hive per 24h, at least 1h between
new filings of different classes, and a fingerprint that was closed upstream
is never re-filed by the same hive while the hive keeps observing the
condition — a close by anyone (maintainer, scanner, close-on-merge) is an
instruction to that reporter to be quiet about that fingerprint. The 7-day
cooldown runs from the later of the close and the last tick that still saw
the condition, so it only expires once the condition has been absent for a
whole week; a recurrence after that is a regression and gets a fresh issue.
The hub relay applies the same rule for relayed reports (a recently closed
fingerprint answers `closed_upstream` and writes nothing). For the scanner
and maintainers this means "already fixed on v5" is a safe reason to close a
self-report even when the reporting hive's build (named in the body)
predates the fix: cite the fixing PR once and close; the reporter will not
re-file or comment again, and picks the fix up on its next build. Filing is also
deferred while the GitHub API budget is not `normal`. Hub-managed hives whose credential is refused by the report repo
(403/404) relay the report to the hub's `POST /api/selfreport/ingest` with
their heartbeat bearer, and the hub files or joins under the App identity.

The hive also remembers the body hash of what it last posted, so a condition
that persists unchanged does not re-comment every cycle. It re-reports only
when the body actually changes, when the issue is gone, or when a previously
recovered condition comes back.

When the condition clears, the hive posts a **recovery** comment
(`self-recovered: yes`). If the hive opened that issue itself, it also closes
it; if a human opened the issue, the hive comments but **leaves it open** —
it will not close someone else's issue.

`runtime-error` issues are never auto-closed, even by the hive that opened
them: when the condition clears for that hive it posts a
`cleared on <hive> at <time>` comment — at most one per 24h when the
condition flaps, and none once the issue is closed — and leaves the issue
for a human to confirm the fix.

## State

Report state lives at `/data/fleet-report-state.json`: the per-criterion epoch
history that drives the two-epoch threshold, and the open-issue records
(number, URL, whether the hive opened it, component, body hash, recovery
flag, and for a rolled-up shortfall the fingerprint of the self-report
tracker it commented on). Deleting
it resets the epoch counters and makes the hive forget which upstream issues
are already open, so a persisting condition can file again.

## Sandbox failure classes

Three runtime-error classes cover sandbox failures that used to be silent:

- `sandbox_job_deadline_exceeded`: a kick Job hit its active deadline. Reported after 3 occurrences for the same repo within 24h.
- `sandbox_verify_failed`: the sandbox verify step failed (for example a pytest timeout). Same threshold.
- `sandbox_relay_refused`: the GitHub read relay refused Job requests with 407, 403 or 503, 5 within 10 minutes. The relay now logs each refusal (throttled to one line per status per 10 seconds) and keeps per-status counters.

Each report carries a short diagnostics bundle: the relay refusal counts, the Job exit reason and a scrubbed tail of the failure output (at most 1500 characters). The dedupe key is the class, the repo and the phase, never an agent or pod name, so one issue covers every agent that hits the same fault.

## The fail-open outbox

When no writer can deliver a report (the direct credential gets 403 and there is no hub relay, or the relay is unreachable), the report is kept in `/data/selfreport-outbox.json` instead of being dropped. One entry per fingerprint, the last error is scrubbed, at most 50 entries, and entries older than 30 days are dropped. The publisher keeps retrying with backoff and removes the entry once a write succeeds. Read the queue at `GET /api/selfreport/outbox` (owner only) or with `hivectl selfreport export`.

## Previewing before you opt in

The evaluation runs on every dashboard status refresh **regardless of the
knob** — dry-run changes only whether anything is written upstream. So you can
leave `enabled` unset (self-hosted) or `enabled: false`, run normally, and read the reports the hive would
have filed on the dashboard's fleet-report panel.

That is the intended way to adopt this: watch the dry-run output until you are
satisfied that what it would send is both accurate and something you are
willing to publish, then opt in.

## See also

- [Fleet health: the verdict and remediation hints](fleet-health.md) — the
  per-hive verdict on `/fleet`, which is about *your* hive's state rather than
  upstream reporting.
- [Fleet drift signals](fleet-drift-signals.md) — per-hive deviation badges.
