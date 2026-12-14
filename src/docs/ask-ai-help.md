# Ask AI help

Ask AI help is an optional **Ask** panel that answers questions about using the
hub and hive dashboards ("where do I pause an agent?") from the Hive docs, with
the sources it used and an "AI generated, may be wrong" label. In Settings and
in the Help menu it is called **Ask Hive**. It is **on by default on a hosted
hive** (hub mode, through the hub relay, no key on the hive) and **off by
default on a self-hosted hive**, which needs its own key. Either way each person
confirms a notice before their first question. The design, threat model and
isolation argument are in
[Dashboard Ask AI help](design/dashboard-ask-ai-help.md) (#19177).

The browser only ever talks to its own dashboard. The dashboard's backend
calls the Kapa.ai Chat API server side: there is no third-party script on the
page and no Content-Security-Policy change, on or off.

## What leaves, and what does not

Per question, and only after the person has confirmed a short notice:

- the question text (refused, not sent, when it looks like a password, token or
  key);
- the label of the dashboard section the person is in, from a fixed list of
  section names in `pkg/askai/sections.go` (turn it off with
  `ask.send_section_label: false`);
- the Kapa.ai integration id and, for a follow-up, the vendor thread id, which
  is kept on the server behind an opaque handle.

Never sent: the person's login, email or role, page content, the URL, hive,
repo, agent or customer names, tokens or cookies. Hive keeps no question or
answer text; audit lines carry outcomes and counts only. Each person can
withdraw with **Stop sending my questions**; that cannot recall what Kapa.ai
already holds, and the notice says so.

## Modes

| Where | `ask.mode` | Who calls Kapa.ai | Key on this process |
|---|---|---|---|
| The hub | always `direct` | the hub | yes, from a Secret |
| A hosted hive | `hub` | the hub, through `POST /api/hub/ask/relay` | no |
| A self-hosted hive registered with a hub | `hub` (opt-in) | the hub, through the same relay | no |
| A self-hosted hive | `direct` | the hive | yes, from a Secret |

A hive in hub mode authenticates to the relay with the per-hive
heartbeat bearer it already has; no new secret is issued and the key never
leaves the hub. The hub applies a per-hive hourly quota and its own hub-wide
limits, and a hub operator can turn the relay off (`HIVE_ASK_RELAY_HIVES=none`)
or refuse single hives (`HIVE_ASK_RELAY_DISABLED_HIVES`). By default the relay
serves hosted hives only. A hub admin can opt in to serving self-hosted hives
registered with the hub (`HIVE_ASK_RELAY_HIVES=registered`); see
[A self-hosted hive on the hub relay](#a-self-hosted-hive-on-the-hub-relay).

## A self-hosted hive on the hub relay

A self-hosted hive registered with a hub can use Ask Hive without ever holding
the Kapa key: the hub holds it and relays the question. Both sides opt in.
Registering a hive ([register-self-hosted-hive.md](register-self-hosted-hive.md)) does not turn Ask Hive on by itself: until the hub admin sets `registered` and the hive opts in below, a registered hive has no Ask Hive. The hub relay refuses a hive it does not serve with the docs link, not an answer; configure `ask.kapa.api_key_file` instead.

- **Hub admin:** set `HIVE_ASK_RELAY_HIVES=registered` on the hub (Ask must be on
  at the hub). Registered hives get a lower hourly cap than hosted ones
  (`HIVE_ASK_LIMIT_REGISTERED_HIVE_PER_HOUR`, default 20, never above
  `HIVE_ASK_LIMIT_HIVE_PER_HOUR`). `HIVE_ASK_RELAY_DISABLED_HIVES` still
  refuses single hives, and every relayed request is audit-logged by hive id.
- **Self-hosted operator:** the hive needs `hub.url` and `hive_id` (it is
  registered with the hub), and an explicit opt-in. It is never on by default:

  ```yaml
  ask:
    enabled: true
    mode: hub
  ```

  The features API (`/api/features`) reports `askServedBy` ("served by your
  hub relay; no key on this hive"); the Settings view shows it once the Ask
  settings UI lands. Each person still confirms the consent notice, and the hive applies
  its per-person limits before anything leaves it. If the hub does not serve
  registered hives, the panel shows the docs link instead.

## A hosted hive: on by default

A hosted hive (`hub.hive_type: hosted`, with `hub.url` and `hive_id` set) has
Ask on in hub mode when `hive.yaml` says nothing about `ask.enabled`. Nothing
needs to be configured on the hive; it works once the hub operator has Ask on
at the hub ([Ask AI help on the hub](hub-deployment.md#ask-ai-help)). Settings,
Features shows **Ask Hive** on, with "On by default for this hosted hive".

To turn it off, the hive owner switches **Ask Hive** off in **Settings,
Features**, which saves `ask.enabled: false`, or sets any of:

```yaml
ask:
  enabled: false   # or: mode: off
```

`HIVE_ASK_ENABLED=false` or `HIVE_ASK_MODE=off` does the same and wins over
`hive.yaml`. The hub operator can also refuse a single hive with
`HIVE_ASK_RELAY_DISABLED_HIVES`, or every hive with `HIVE_ASK_RELAY_HIVES=none`.
A hosted hive with no hub link or no hive id gets no default; if Ask is
switched on there, Settings says why it stays off.

## Turning it on for a self-hosted hive

A self-hosted hive is **off by default**: it has no vendor key. If it is
registered with a hub that serves registered hives, use
[the hub relay](#a-self-hosted-hive-on-the-hub-relay) instead. Otherwise (no
hub, or a hub that does not serve it) it calls Kapa.ai itself with
its own key:

1. In the Kapa project, create an HTTP API integration and an API key.
2. Put the key in a file under `/secrets` or `/data/secrets`, from a Secret
   (Kubernetes) or a read-only bind mount (Docker Compose, Podman). For
   Kubernetes:

   ```sh
   kubectl -n <hive-namespace> create secret generic hive-ask-kapa \
     --from-file=api-key=<path-to-key-file>
   ```

   and mount it at `/secrets/kapa` in the hive container.
3. Set in `hive.yaml` (or the matching `HIVE_ASK_*` env):

   ```yaml
   ask:
     enabled: true
     mode: direct
     kapa:
       project_id: <project id>
       integration_id: <integration id>
       api_key_file: /secrets/kapa/api-key
   ```

   The project id and integration id are configuration, never committed to a
   repository; the config export redacts them.
4. Settings, Features shows **Ask Hive** on, or the reason it stays off.

The hive applies the same limits as the hub to its own traffic; a busy shared
vendor quota shows "Busy, try again in N seconds" and the docs link.

## Using the panel

A self-hosted hive with no hub link shows **Ask Hive** in the Help menus even with Ask off. It opens a note explaining that registering with the Hive Commons hub is not enough on its own: the hub must serve registered hives and this hive must opt in (see [A self-hosted hive on the hub relay](#a-self-hosted-hive-on-the-hub-relay)). Operators with their own Kapa.ai key set `ask.kapa.api_key_file` in `hive.yaml` ([Turning it on for a self-hosted hive](#turning-it-on-for-a-self-hosted-hive)), which works whether or not the hive is registered.

With Ask on, the hive dashboard shows **Ask Hive** in the Help menu, right
after Getting started: in the top bar **? Help** menu and in the sidebar
**Help** group. The hive dashboard header has no separate **Ask** button; the
Help menu item is its entry. The hub dashboard keeps an **Ask** button in its
header, since its header has no Help menu. Either opens a panel,
titled **Ask Hive**, docked to the side (a bottom sheet on a phone). Choosing
Ask Hive closes the Help menu (and the navigation drawer on a phone) first; it
works with a tap, a click, or Enter and Space from the keyboard. The first time, it shows the
notice and **I understand, continue**; after that the person types a question
(Enter to send, Shift+Enter for a new line) and gets an answer, with
paragraphs, lists and code blocks laid out but never rendered as HTML, a
**Sources** list and the "AI generated, may be wrong" label. The label of the
section in view, or of the open Settings tab, goes with the question. Every
state has a docs link for the section in view. Escape closes the panel and
returns focus to the **? Help** button on the hive dashboard (the **Ask** button
on the hub); answers and errors are announced to
screen readers. With Ask off, or when the backend says Ask is not on for the
person, neither the hub's button nor the Help menu items are shown, and with Ask off
the page loads nothing for it.

## Configuration keys

| Key | Env | Default | Meaning |
|---|---|---|---|
| `ask.enabled` | `HIVE_ASK_ENABLED` | on for a hosted hive, off otherwise | The owner or operator switch. It makes the panel available; each person still consents. An explicit `false` always wins. |
| `ask.mode` | `HIVE_ASK_MODE` | `hub` for a hosted hive, `off` otherwise | `off`, `direct` or `hub`. `off` keeps Ask off even on a hosted hive. |
| `ask.kapa.project_id` | `HIVE_ASK_KAPA_PROJECT_ID` | unset | Direct mode only. Never logged or returned by an API; redacted in the config export. |
| `ask.kapa.integration_id` | `HIVE_ASK_KAPA_INTEGRATION_ID` | unset | Direct mode only. Same handling. |
| `ask.kapa.api_key_file` | `HIVE_ASK_KAPA_API_KEY_FILE` | unset | Direct mode only. A file under `/secrets` or `/data/secrets`, mounted from a Secret. |
| `ask.send_section_label` | `HIVE_ASK_SEND_SECTION_LABEL` | on | Send the closed-list section label with the question. |
| `ask.limits.person_per_minute`, `ask.limits.person_per_hour` | `HIVE_ASK_LIMIT_PERSON_PER_MINUTE`, `HIVE_ASK_LIMIT_PERSON_PER_HOUR` | 3, 20 | Per person, with one question in flight. |
| `ask.limits.global_per_minute`, `ask.limits.in_flight`, `ask.limits.daily` | `HIVE_ASK_LIMIT_GLOBAL_PER_MINUTE`, `HIVE_ASK_LIMIT_IN_FLIGHT`, `HIVE_ASK_LIMIT_DAILY` | 4, 2, 500 | Process-wide. The per-minute cap is a fifth of Kapa.ai's 20 per minute per-team limit and is never allowed above half of it. |
| `ask.limits.hive_per_hour` | `HIVE_ASK_LIMIT_HIVE_PER_HOUR` | 60 | Read by the hub: relayed questions per hive per hour. |
| `ask.discord.enabled` | `HIVE_ASK_DISCORD_ENABLED` | off | The Discord front-end ([Ask on Discord](#ask-on-discord)). Needs Ask itself on too. |
| `ask.discord.channel_ids` | `HIVE_ASK_DISCORD_CHANNEL_IDS` (comma list) | unset | The watched text or forum channels, by id. Required. |
| `ask.discord.bot_token_file` | `HIVE_ASK_DISCORD_BOT_TOKEN_FILE` | `/data/secrets/ask_discord_bot_token` | The bot token, under `/secrets` or `/data/secrets`. Read through the keystore; never logged. |
| `ask.discord.escalation_channel_id` | `HIVE_ASK_DISCORD_ESCALATION_CHANNEL_ID` | unset | Where a link to an unanswered question is posted. Unset: the 🙋 reaction only. |
| `ask.discord.channel_per_hour` | `HIVE_ASK_DISCORD_CHANNEL_PER_HOUR` | 30 | Questions per watched channel per hour, its threads included. |

If `ask.enabled` is on but a value is missing or the key file is unreadable,
Ask stays off, Settings shows the reason, and one warning line is logged that
names no value.

## Ask on Discord

The hive can answer questions in a community Discord channel through the
same Ask path as the panel (#22099): direct mode with this hive's own key,
or the hub relay in hub mode. It runs inside the hive process, so it shares
the panel's limits, breaker, daily budget and audit log. It is off by
default.

- **Trigger.** A person mentions the bot in a watched channel, or in a thread
  or forum post under one: `@Ask Hive how do I pause an agent?`. Replying to
  one of its answers mentions it too (while the reply ping is on, Discord's
  default) and continues that conversation, for the person who asked only. A
  reply with the ping turned off does not mention the bot, so it is ignored. Nothing else is read: the bot asks Discord for no
  privileged intent, and without the Message Content intent Discord sends the
  text of a message only when it mentions the bot.
- **Consent.** The bot posts and pins a notice in each watched text channel
  saying what is sent to Kapa.ai and that answers are AI generated. Mentioning
  the bot under that notice is the consent the panel asks for with its dialog.
  A forum channel takes no plain messages: copy the notice (the bot's reply to
  a bare mention) into the forum's guidelines.
- **What is sent.** The question text only, with mentions removed. A message
  that looks like a token, password or key is refused before anything leaves
  the hive; the reply asks the person to delete it. The person is counted
  under a hash of their Discord id; the id, name and server are not sent.
- **Answers.** A reply to the question with the answer, its cited sources and
  the AI label. With no cited answer the bot says so, adds 🙋 to the question
  and, if `escalation_channel_id` is set, posts a link to it there for the
  maintainers (the link, not the text).
- **Limits.** The panel's per-person limits apply per Discord account, and
  `channel_per_hour` caps each watched channel. Every reply counts against
  that cap, including the notice for a bare mention and refusals. Past the cap
  the bot says so once and then stays quiet until the hour resets.

To set it up:

1. Create a bot in the Discord developer portal. Leave every privileged
   intent off. Invite it with the `bot` scope and View Channel, Send Messages,
   Send Messages in Threads, Read Message History, Add Reactions and Pin
   Messages (or Manage Messages) in the watched channels, and Send Messages
   in the escalation channel.
2. Put the token in a file under `/data/secrets` (or mount a Secret under
   `/secrets`), for example `/data/secrets/ask_discord_bot_token`. A
   plaintext file under `/data/secrets` is sealed by the keystore on first
   read.
3. Set `ask.discord.enabled: true` and `ask.discord.channel_ids` (turn on
   Developer Mode in Discord, then Copy Channel ID). Ask must be on.

The hive checks the settings every 30 seconds, so changes need no restart;
turning it off closes the Discord connection. If it stays off, one log line
names the reason without any value.

## Failure and fallback

Every state keeps a plain docs link: not consented, Kapa.ai or the hub
unreachable or busy (`429` backs callers off for its `Retry-After`), the circuit
breaker open after repeated failures, a refused question, or an answer with no
source on the allowlist (`docs.hivecommons.dev` and the docs path of
`hivecommons/hive` on GitHub), which is shown as "No cited answer found in the
docs" rather than as an answer. A hive whose relay is refused never falls back
to a key it does not hold.

## API

Hive dashboard: `GET /api/ask/status`, `PUT` and `DELETE /api/ask/consent`,
`POST /api/ask` (see `dashboard/openapi.json`); every route answers `404` while
Ask is off. Hub: the same routes plus `GET /api/ask/stats` and the relay, in
the [hub API reference](api-reference/hub-saas.md).

## Verifying a rollout

Run these after the Kapa key exists and Ask is switched on, first on the hub,
then on one hosted hive, then on one self-hosted hive. Use a test account that
has consented; nothing here needs a production change beyond the switch.

1. **Hub, off first.** With `HIVE_ASK_ENABLED` unset, `GET /api/ask/status` and
   `GET /ask-panel.js` on the hub answer `404`, the dashboard has no **Ask**
   button, and `kubectl -n hive-hub logs deploy/hive-hub -c hub` shows no `ask:` line.
2. **Hub, on.** Set the env and the Secret ([hub
   steps](hub-deployment.md#ask-ai-help)), restart, and check the log for
   `ask: enabled` (and no `ask: requested but staying off`). Open My Hives, click
   **Ask**, confirm the notice, and ask "Where do I add a hosted hive?". Expect an
   answer with at least one source on `docs.hivecommons.dev` and the AI label.
3. **Refusal.** Ask a question containing a fake token such as
   `ghp_` followed by 30 letters. Expect "This looks like it contains a password,
   token or key" and, in the Kapa analytics, no new question.
4. **Withdraw.** Click **Stop sending my questions**, ask again, and expect the
   notice instead of an answer.
5. **Hosted hive.** On a hosted hive with no `ask` block, Settings, Features
   shows **Ask Hive** on and **Ask mode** `hub` by default. Open **? Help**, then **Ask Hive**, confirm, and
   ask "Where do I pause an agent?". Expect an answer linking to the dashboard sections or agents
   docs. The hub log shows `audit: ask request` with `hive=<that hive>`; the hive
   log shows `audit: ask request` with `relay=true`. Neither line carries the
   question.
6. **Self-hosted hive.** Configure direct mode as above, restart, and ask the
   same question. The hive log shows `ask: enabled mode=direct`.
7. **Fallback.** On the self-hosted hive point `ask.kapa.api_key_file` at an
   empty file and restart: Settings shows why Ask stays off and the button is
   gone. Restore it.
8. **Off again.** Turn **Ask Hive** off on the hosted hive (this saves
   `ask.enabled: false`) and turn Ask off on the hub. The button
   disappears on the next reload, the routes answer `404`, and the hub's
   `GET /api/ask/stats` (while on) showed the counts by outcome for the test.
9. **What left.** In Kapa analytics, the test questions appear with the section
   label prefix (`Dashboard section: ...`) and nothing else: no login, URL or
   hive name.

