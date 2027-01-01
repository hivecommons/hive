# Hosted Hive Hub onboarding

The hosted Hive Hub at <https://hive.hivecommons.dev> is the no-cluster path for
trying Hive. The hub hosts the OAuth-protected onboarding pages, lists public
hives, and provisions spoke dashboards for approved requests. The legacy
`https://hive.kubestellar.io` hostname redirects during the cutover; use
`https://hive.hivecommons.dev` for new bookmarks and configuration.

The public `/contribute` join funnel is checked every six hours from a GitHub-hosted runner by
`.github/workflows/contribute-funnel-canary.yml` (`src/scripts/contribute-funnel-canary.sh`); when the
landing page is unreachable, lists no hives, or a listed hive does not answer — including a canary run
cancelled by its own timeout — an issue labelled `contribute-canary` is opened or updated with the
failing check and its output.

This guide follows the current hub and dashboard UI:

- hub routes such as `/login`, `/get-started`, `/dashboard`, `/my-hives`, and
  `/fleet` are registered in `src/pkg/hub/server.go`, `src/pkg/hub/saas.go`, and
  `src/pkg/hub/oauth.go`;
- the request wizard labels are **Login**, **Your Repo**, and **Request** in
  `src/pkg/hub/static/get-started.html`;
- the spoke dashboard settings tabs are rendered by
  `src/pkg/dashboard/static/index.html` as **Forge App**, **Model Gateways**,
  **Budget**, **Repos**, and the per-agent **General** tab.

## 1. Sign in

1. Open <https://hive.hivecommons.dev>.
2. Click **Sign in** or open <https://hive.hivecommons.dev/login>.
3. Complete the GitHub login. The hosted hub uses your GitHub identity to know
   who is requesting the hive; the wizard says it requests no account
   permissions and stores no password.
4. After login, open **My Hives** from the header or go to
   <https://hive.hivecommons.dev/dashboard>. The same dashboard is also aliased
   at `/my-hives`.

## 2. Request a hosted hive for a repo

1. Click **Get Started** or **Request a Hive**, or open
   <https://hive.hivecommons.dev/get-started>.
2. In **Your Repo**, paste the repository URL the hive should manage. Accepted
   examples in the UI include `github.com/my-org/my-repo` and
   `https://github.ibm.com/my-org/my-repo`. GitHub.com and GitHub Enterprise are
   supported; GitLab/Gitea/Forgejo URLs are rejected by the wizard today.
3. In **Request**, pick the starting ACMM level. The wizard currently offers
   L1–L3 and marks **L3 — Quality-Gated (Measured)** as the recommended start.
   L4–L6 appear as **Available after provisioning** because higher automation is
   advanced from the spoke dashboard after the hive is running.
4. Add optional contact details, review the summary, and click **Request a
   Hive**.
5. Wait for an admin to approve and provision the request. When the hive is
   ready it appears under **My Hives** with its dashboard URL.

### Notify Discord when a request is filed

Hub operators can mirror each new hosted-hive request into the community
Discord `#requests` channel. In Discord, open **Channel settings →
Integrations → Webhooks → New Webhook** for `#requests`, then copy the webhook
URL. Store it as a hub secret and expose it only to the `hive-hub` container:

```yaml
env:
  - name: HIVE_HUB_DISCORD_REQUESTS_WEBHOOK
    valueFrom:
      secretKeyRef:
        name: hive-hub-secrets
        key: HIVE_HUB_DISCORD_REQUESTS_WEBHOOK
        optional: true
```

The same value can also be configured in hub YAML as
`hub.notifications.discord.requests_webhook_url`, but the environment variable
is preferred for Kubernetes because the Discord URL is a secret. The hub posts
only after a new provision request is persisted; edits, approvals, denials, and
status changes do not send messages.

## 3. Finish first-run setup on the spoke dashboard

Open the hive dashboard from **My Hives**. The dashboard's welcome checklist and
settings tabs guide the rest of setup.

### Install or authorize the GitHub App

The hosted wizard does not ask you to install the GitHub App before
provisioning. After provisioning, the spoke dashboard prompts you with the
right install link for the GitHub host your repo lives on.

Use either:

- the welcome checklist action **Install GitHub App**; or
- **Settings → Forge App**, where the **Active config** card shows the App ID,
  App slug, API URL, Base URL, Installation ID, key fingerprint, and **Auth
  state**. If installation is missing, click **Install GitHub App on
  `<host>`**, finish the GitHub install/authorization flow, then click
  **Re-check**.

When adding more repos later, use **Settings → Repos**. The add flow checks
GitHub App access and, when needed, offers **Install/authorize the App for
`<org>`** followed by **Re-check & add**.

### Configure model gateways and keys

Open **Settings → Model Gateways** when an agent uses OpenRouter, LiteLLM, vLLM,
llm-d, watsonx, or another OpenAI-compatible endpoint. When you save a new
gateway key, Hive rewrites the persisted key file and immediately refreshes the
in-pod proxy routes for already-running agents, so the next kick uses the new
key without a manual agent restart. The gateway row shows the SHA-256 of the
effective key (first 12 hex characters, full value on hover) and the settings
API returns the same hash as `keySHA256`; compare it with LiteLLM's key hash to
verify which key agents will present. Hive logs this hash as `api_key_sha256`
when an inference route is set, never the key itself.

- Click **+ Add gateway** for a manual gateway. The form has **Preset**,
  **Name**, **Endpoint URL**, **API Key**, optional **Key name**, and **Default
  Model** fields. Keys are stored privately on the hive and are not written into
  `hive.yaml`, logs, or config downloads.
- Click **⚡ Fund this hive with OpenRouter** to generate an OpenRouter
  authorization QR/link. A scoped OpenRouter key is stored as the `openrouter`
  gateway when authorization completes.
- The same connected `openrouter` key can enable the optional
  [Jev smart classifier](jev-smart-classifier.md) from **Settings → Smart
  classifier**; the classifier status reads key presence only and never exposes
  the key value.
- Use **Test** on a saved gateway. Success reads `OK — N models available`.
  Failures are shown as `Connection failed: ...` and classify common causes such
  as an auth rejection (`HTTP 401`), DNS/connectivity, `5xx`, or budget/rate
  limiting (`HTTP 429`).

### Log in Copilot-backed agents

Agents that use `copilot` need a device-flow login on the spoke. The welcome
checklist calls this **Log in once per method** and explains that one Copilot
login covers every Copilot agent. Use the checklist **Show me** action or open an
agent terminal with the cyan **▶ terminal** button and complete `/login` in the
CLI when prompted. The login modal shows a device code, **Copy**, **Open GitHub
→**, and a polling status until authorization finishes.

### Confirm budget and ACMM settings

- Open the maturity-level dialog from the amber ACMM badge to confirm the hive's
  ACMM level. The hosted request starts at the selected level, but higher levels
  should be earned as CI, coverage, and operator trust improve.
- Open **Settings → Budget** to set **Total Tokens**, **Period (days)**, and
  **Critical Percent**. The UI notes that an exhausted budget suppresses most
  kicks; per-agent exemptions are available on the same tab.

### Set your communication persona

Hive records a per-user communication persona on the spoke, in
`/data/chat-personas.json` on the hive's data volume, so it survives restarts.
The record is intentionally scoped: persona data describes how summaries should
be phrased, not what agents may do. It contains `persona.depth` (`outcomes` or
`technical`), `persona.summary_length` (`short`, `standard`, or `detailed`),
and free-text notes. It is stored separately from hive ACMM level and agent mode
settings, and it is not sent to the hub.

Records are keyed by chat transport and that transport's author ID (a Slack
user ID, a Discord user ID, a Matrix user ID, and so on). Nothing maps one
transport's ID to another's, so someone who talks to the hive over both Slack
and Discord has a separate persona on each; run `!persona setup` once per
transport. If the file cannot be read at startup (for example it is not valid
JSON), the spoke logs `chat persona store unavailable`, leaves the file
untouched for repair, and keeps personas in memory until the next restart.

In the chat spine, run `!persona setup` to answer the three onboarding
questions. Use `!persona show` to inspect the current record and
`!persona set <key> <value>` to edit one field. Run summaries use the author's
persona for their default depth; `!runs <key> more` always expands to the
technical view without changing the persona or any autonomy setting.

#### Persona learning (default off)

Hive can propose persona changes from observed behaviour, so depth converges
toward what each person actually reads without a settings change. It is off
unless the operator sets `persona.learning.enabled: true` in the hive config or
turns on **Persona learning** under Settings -> Features. Learning never
changes a persona on its own and never touches ACMM, agent mode, or any other
autonomy setting: the persona record and the autonomy configuration share no
key, and the adjustment code in `pkg/persona` is stdlib-only, both enforced by
tests.

Three explicit signals are counted per user on the persona record (counts
only, never transcripts):

- `expanded`: the user asked `!runs <key> more` after seeing a summary.
- `skipped`: the user approved or rejected a run without expanding it, via
  `!runs approve`/`!runs reject` or a plain `approve`/`reject` reply to the
  checkpoint prompt.
- `re-asked`: the user asked `!runs <key>` again for a summary they had
  already seen and not expanded.

Adjustment rule: when the same-direction count reaches
`persona.learning.threshold` (default 5) inside
`persona.learning.window_days` (default 7), Hive proposes ONE step, never more
per window: expansions and re-asks move `persona.depth` from `outcomes` to
`technical`, then `persona.summary_length` up one notch; skips move `depth`
from `technical` to `outcomes`, then `summary_length` down one notch. A record
at the top or bottom of the ladder gets no suggestion, so a second week of
expansions cannot push past `technical`/`detailed`. Counters reset when a
suggestion is made or the window rolls over.

The user must confirm every change:

- `!persona suggestions` lists pending proposals with their evidence, for
  example `set depth from outcomes to technical (evidence: 5 expansions in 7
  days)`.
- `!persona accept <n>` applies one proposal and writes a `persona_adjusted`
  audit entry naming the user, the key, the old and new values, and the
  evidence.
- `!persona reject` dismisses the pending proposals; nothing changes.
- `!persona show` lists the last adjustment and its evidence.
- `!persona undo` reverts the last adjustment and pins the persona;
  `!persona pin` pins without reverting. A pinned persona collects no signals
  and receives no suggestions until `!persona unpin`.

This reconciles the original #8363 "automatic adjustment" request with the
safer shipped design: Hive learns from behaviour, but adjustment is
deliberately a confirmed suggestion because a silent persona mutation would be
hard to notice, hard to attribute, and too easy to confuse with an autonomy
change.

Users without a persona record are never counted; run `!persona setup` first.

## 4. Read the Fleet page

Open <https://hive.hivecommons.dev/fleet>. The page title is **Fleet health** and
the table columns are **Hive**, **ACMM**, **Mode**, **Version**, **Divergence
(expects · running · able)**, and **Output (90d)**.

Key signals:

- A **Spoke charter** under the hive name comes from `project.charter`. A
  **Hub override** takes precedence until a hub admin removes it. Hive owners
  and hub admins also see who set the override. Select **show healthy** if the
  hive is hidden by the default filter.
- The left dot summarizes the hive as problem, warning, ok, unknown, offline, or
  parked.
- The **WHY** chip and remediation line explain non-green rows when the hub has a
  specific fix.
- **Divergence (expects · running · able)** compares how many agents the governor
  expects, how many are running, and how many can actually work. A **PROBLEM**
  chip means the governor expects agents to be on but they are blocked.
- Agent restart storms are also surfaced as problem chips when a reported agent
  reaches `HIVE_HUB_AGENT_RESTART_PROBLEM_THRESHOLD` restarts in 24 hours
  (default `5`). Owners/admins can click **reset** beside the chip to start
  counting from the reset point while troubleshooting recurrence.
- Capability chips show green/amber/red/gray for able/partial/blocked/unknown,
  with ticks for issue, PR, and merge capability.
- Filters at the top let you narrow by **problems only**, **advisory output**,
  **budget**, and **gh app** health.
- Per-hive drift badges (`heartbeat-stale`, `duplicate-spoke`, `identity-split`,
  `version-absent`, and more) flag rows whose state deviates from the fleet or
  cannot be trusted. Each kind, its severity, and who is expected to fix it
  (hive owner vs hub operator) are listed in the
  [fleet drift signals reference](fleet-drift-signals.md).

For the open issues and pull requests the hives you can see are working on,
open **📡 Fleet activity** (next to **🔬 Evidence**) or
<https://hive.hivecommons.dev/activity>. It is a read-only board that refreshes
every 15 seconds and says which hives are stale or not reporting. See
[Hub Fleet activity page](hub-fleet-activity.md).

## 5. Upgrade, restart or pause a self-hosted hive from the hub

If you registered your own hive through the self-service form, the
**Self-hosted hives** list on **My Hives** has an owner-action button row on
every entry: **Upgrade now**, **Restart**, **Pause** and **Resume**, next to
**Rotate key** and **Remove**. Only the GitHub login that registered the hive
sees them; a hub admin cannot queue an action for someone else's hive.

- **Upgrade now** asks for a release channel (`stable`, `candidate` or `edge`) or
  a commit SHA. A channel pulls `ghcr.io/hivecommons/hive:<channel>`; a SHA
  pulls `ghcr.io/hivecommons/hive:<first 7 characters>`.
- **Restart** restarts the hive.
- **Pause** and **Resume** engage and release the fleet breaker, the same
  mechanism as the pause button on the hive's own dashboard.

The hub carries each action in the reply to the spoke's regular heartbeat,
without an inbound connection. The spoke runs it only after it verifies your
own signature (see [Local authorization](#local-authorization)), then reports
the outcome on its next heartbeat. The badges on the entry show:

| Badge | Meaning |
|---|---|
| `pending` | Queued; no heartbeat has taken it yet. |
| `delivered` | Carried in a heartbeat reply; no result reported yet. |
| `done` | The hive verified the approval and applied or started the action. |
| `failed` | The hive verified the approval, but the action failed. Hover for the reason. |
| `rejected` | The hive refused it: the kind is not in `hub.owner_actions`, the key or owner does not match, or the approval expired or was already used. |

On Docker Compose, `done` for an upgrade or channel switch means the helper
was started, not that it finished. Check the spoke's dashboard upgrade state
for the outcome. My Hives keeps the first result it receives for each action.

How each action runs depends on how the hive is deployed:

| Action | Podman standalone | Docker Compose | Kubernetes |
|---|---|---|---|
| Upgrade / channel switch | Writes a request for the host's `hive-upgrade-request` unit, same as the dashboard **Upgrade** | Runs the dashboard's Compose upgrade helper | Patches its own Deployment image |
| Restart | Writes a restart request for the host unit | Not supported (reported as `failed`); restart from the host | Rollout-restarts its own Deployment |
| Pause / Resume | Fleet breaker | Fleet breaker | Fleet breaker |

The API also accepts `reset_agent_restarts` (optional `agents` argument: a
comma-separated list; empty means every agent), which clears the agents'
restart counters.

### Local authorization

The spoke requires both a verified heartbeat reply and a separate, unexpired
Ed25519 approval from the owner. The hub signature and `requested_by` alone
are not owner proof. The spoke checks the local `dashboard.authorized_users`
owner role as well as both of these settings, read at spoke startup:

```yaml
hub:
  owner_action_public_key: "<64 hex characters: the owner's raw Ed25519 public key>"
  owner_actions:
    - upgrade
    - restart
    - breaker
    - reset_agent_restarts
```

An unset key or empty list denies all requests. Enroll only the public key on
the spoke; keep the private key with the owner, separate from the hub's signing
key. The self-service credential fence is unchanged.

Create the key once, on a machine you control, and paste the printed
`hub:` block into the hive's `hive.yaml`:

```bash
hivectl owner-action keygen --key-file ~/.config/hive/owner-action.key
```

When you click a button, My Hives shows the signing command for that action.
Replace `<owner-key>` with the path to your key, then run the command and paste
its one-line JSON output into the dialog:

```bash
hivectl owner-action sign --key-file ~/.config/hive/owner-action.key \
  --hive byo-alice--lab --owner alice --kind upgrade --arg channel=stable
```

An approval is valid for 10 minutes by default (`--ttl`, at most 15m) and
for one action ID. The spoke records each approved ID in
`owner-actions-consumed.json` in its state directory (`/data` by default)
before it runs the action, so a replayed or redelivered approval never runs
twice, even across restarts. If that file cannot be written, the spoke does
not run the action and reports `failed`.

For API clients, the owner-only `POST /api/hub/selfservice/hives/{id}/action`
accepts `id` (a unique client-generated action ID), `kind`, optional `args`,
and `approval` with `expires_at` (Unix seconds, no more than 15 minutes ahead)
and `signature` (unpadded base64url). `hivectl owner-action sign` prints
exactly these fields. To sign without hivectl, sign the bytes produced by
`OwnerActionSigningPayload` in `pkg/spoke`: compact Go JSON with `domain`
(`hive-owner-action/v1`), `hive_id`, `id`, `kind`, `args` (keys sorted; omit if
empty), `requested_by` (the registered owner's login), then `expires_at`.
Do not include a trailing newline. The hub transports the approval; it does
not verify or mint it. A request without an approval is queued but the
hive rejects it.

The build line uses the last heartbeat to show the running version, channel,
behind count, upgrade state and reported upgrade outcomes. Self-hosted hives
do not use the hub's hosted upgrade schedule. For Podman Quadlet, Kubernetes,
and Compose, My Hives cannot see any timer or timezone configured on the
deployment host. As a result, the schedule picker, **Start now**, and
**Move today's upgrade** are read-only or disabled.

## 6. Graduating from the hosted hub

The hosted hub is the on-ramp, not a permanent home. The service is
best-effort and evaluation-grade, and unconfigured or inactive hives are
reaped to free capacity (see
[Common problems and fixes](#common-problems-and-fixes)). When a fleet
outgrows it, you move to your own infrastructure. There is no supported
end-to-end migration from the hosted hub to another hub: the hive's spoke
state can travel in an owner backup, but some secrets and everything the hub
records about the hive stay behind. This section is the runbook for that move.

### Before you leave the hosted hive

Do these while the hosted hive is still active, because reaping does not wait
for them:

- **Set and escrow a backup key**, then take a backup. In **Governor Config →
  Security → Backup → Set key**, enter a key you keep outside the hive, then
  use **Back up this hive** from the avatar menu
  ([Owner-triggered spoke backup](backup-restore.md#owner-triggered-spoke-backup)).
  The encrypted archive carries the dashboard and runtime config
  (`hive.yaml.dashboard`, `hive.yaml.runtime`), `hive-id`, `hive-state.json`,
  the GitHub App key files and the bead ledger. The key is never stored in the
  archive, so an archive without its escrowed key cannot be restored.
- Optionally download **Export effective config (JSON)** from the same menu
  ([Config export is not a backup](backup-restore.md#config-export-is-not-a-backup))
  as a readable record of the configuration. It redacts secrets and is not
  restorable on its own.
- Note the model gateway endpoint URLs (**Settings → Model Gateways**). Gateway
  keys are kept in a private file outside `hive.yaml` and are not shown back to
  you, so retrieve them from wherever you stored them; plan to re-enter them.
- Archive anything you want to keep from the hub's own pages (timeline,
  activity, usage). Those records live on the hosted hub, not in the spoke
  backup, and disappear with the hive. The issues and PRs the hive acted on
  stay in your forge.

Communication personas are per-user chat records (set with `!persona`, see
[Set your communication persona](#set-your-communication-persona)), not
per-agent dashboard settings. They are not in the backup's file list, so
people re-run `!persona setup` on the new hive.

### Standing up the replacement

1. Run your own spoke: pick a runtime —
   [Docker Compose](quickstart-docker-compose.md),
   [Podman](quickstart-podman.md) or
   [Kubernetes](kubernetes-deployment.md) — or follow the standalone path
   in [manual-provisioning.md](manual-provisioning.md). A spoke works with
   no hub at all.
2. Bring the configuration across. Either restore the backup onto the new
   spoke's empty data volume before its first start with `hive-backup restore`
   and the escrowed key
   ([Restoring a spoke backup archive](backup-restore.md#restoring-a-spoke-backup-archive)),
   or re-create it by hand from your export. A restored spoke keeps the hosted
   hive's `hive-id`, so stop using the hosted hive once the new one is running.
3. Re-enter the model gateway keys, then confirm forge access: install your own
   GitHub App or provide a token, and check the repo list under
   [Settings → Repos](settings.md#repos).
4. If you still want fleet visibility while owning the spoke yourself,
   list it on the hosted hub through self-service registration
   ([register-self-hosted-hive.md](register-self-hosted-hive.md)).
   Graduating the spoke is a separate step from graduating the hub.
5. To graduate the hub itself, deploy your own
   ([hub-deployment.md](hub-deployment.md)) and point the spoke's `hub.url`
   at it
   ([Registering spokes to your hub](hub-deployment.md#registering-spokes-to-your-hub)).
6. Set up webhook delivery for the new spoke. A hosted hive needs no forge
   webhook of its own: GitHub delivers App events to the hub, which relays
   them. A self-hosted spoke needs its own webhook
   ([Self-hosted hive](webhooks.md#self-hosted-hive)). Also update bookmarks
   and any CI jobs that referenced the hosted hive's URL.

The hosted hive needs no formal decommissioning. Once it goes inactive it is
eventually reaped, which is the expected end state of a graduation, not a
failure.

## Common problems and fixes

| Symptom | Likely cause | Fix |
|---|---|---|
| Gateway test says `Connection failed` or the fleet diagnosis says `inference auth` | The gateway key is stale, rejected (`HTTP 401`), DNS/connectivity failed, or the provider returned a budget/rate-limit response. | Open the spoke dashboard, go to **Settings → Model Gateways**, edit the affected gateway, update **Endpoint URL** or **API Key**, and click **Test**. |
| Copilot agents show `stuck at login` or fleet remediation says **Copilot device-flow login on the spoke dashboard** | The Copilot CLI has no usable device-flow login in the spoke. | Open the hive dashboard, use **Log in once per method**, or open **▶ terminal** and run `/login` in the Copilot CLI. |
| Fleet shows `budget exhausted`, `budget critical`, or remediation says **Raise or reset the budget limit (Settings → Budget)** | The governor token budget is depleted or set too low. | Open **Settings → Budget**, raise **Total Tokens**, adjust **Period (days)**/**Critical Percent**, or exempt a specific agent if it must keep running. |
| GitHub App health is `broken`, `not-installed`, or repo add says the App needs access | The GitHub App is not installed on the org/repo, points at the wrong installation, or lacks access after a repo/org change. | Open **Settings → Forge App**, click **Install GitHub App on `<host>`** or **View App settings**, complete the GitHub flow, then click **Re-check**. For repo additions, use **Install/authorize the App for `<org>`** and **Re-check & add**. |
| A requested hive disappeared or the old per-hive URL times out | Unconfigured or inactive hosted hives can be reaped to free capacity. | Request a new hive at <https://hive.hivecommons.dev/get-started>, install the Forge App in the first session, and update bookmarks to the new URL. If you were planning to move off the hosted hub, start from [Graduating from the hosted hub](#6-graduating-from-the-hosted-hub) instead of re-requesting. |
| **Settings → Hub → Dashboard URL** is read-only ("Owned by the hub (heartbeat)"), or saving a new value answers `409` | On a hosted hive the hub owns `hub.dashboard_url`: its ingress terminates the hostname and the heartbeat delivers the vanity URL, so a local edit would be reverted by the next beat — and until then it would be the OAuth callback origin, so a typo could lock you out. | Nothing to fix: the field records where the hub serves your dashboard. To serve it from a different host of your own, set `dashboard.public_url` (it takes precedence for OAuth and is never overwritten by the heartbeat). |

## Getting help

If **Ask** is available, use it for navigation questions. To add another
monitored repo to an existing hive, open that hive from **My Hives**, then
use [Settings → Repos](settings.md#repos). To pause a worker, use the
[agent card on the hive dashboard](dashboard.md#pausing-an-agent); neither
action is a hub setting.

Ask is off by default. When offered, it asks for your consent in the panel
before sending your question and, if enabled, a fixed section label to
Kapa.ai. Consent is per person and stored by the hub; you can withdraw it
in the panel. Do not enter secrets or private details. If Ask is unavailable,
use the docs directly. See [Ask data and consent](telemetry.md#ask-ai-help).

- For project questions or hosted-hub problems, open an issue in
  <https://github.com/hivecommons/hive/issues> and include the hive name, repo,
  and the visible fleet/dashboard error text. Do not include API keys, private
  keys, cookies, or tokens.
- For self-hosted hub operation, use the [self-hosted hub deployment guide](hub-deployment.md),
  [fleet health guide](fleet-health.md), and [troubleshooting guide](troubleshooting.md).
