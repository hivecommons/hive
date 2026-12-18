# Inbound issue intake

Inbound issue intake lets an operator file a GitHub issue by typing an idea
into a chat channel (#25186): away from a laptop, the whole interaction is
one message from a phone. The message becomes an issue in the repository the
channel is bound to, opened by the hive through the same `CreateIssue` path
every hive filer uses, so it carries a provenance label, ensured labels and
the exact-title dedupe. The intake is **off by default** and fails closed:
nobody but the hive's configured operators can file, and a channel that is
not bound files nothing.

The intake core (`pkg/issueintake`) is transport-agnostic: it knows
messages, channels, operators and repos, and nothing about any chat system.
Discord is the first transport (`pkg/intakediscord`), reusing the gateway
client the [Ask on Discord](ask-ai-help.md#ask-on-discord) front-end runs
on. A second transport (Slack, a plain inbound webhook) can reuse the same
message-to-issue path without touching it.

## How a message becomes an issue

1. An operator sends a message in a bound channel (by default, one that
   mentions the bot; see [File every message in the
   channel](#file-every-message-in-the-channel) for the alternative).
2. The transport checks the sender against the operator allowlist. Anyone
   else is refused: the refusal is logged with the audit line
   `intake refused`, and the channel stays quiet, so a non-operator learns
   nothing about the intake.
3. The message id is the idempotency key. A delivery whose id is already in
   the ledger is answered with the issue it filed, and nothing is filed
   again.
4. The first line of the message becomes the issue title; the rest becomes
   the body. A first line of `repo: owner/name` overrides the channel's
   binding and is consumed, so the next line is the title.
5. The issue is created in the bound repository with the configured labels
   and the `origin/intake` provenance label. The body ends with a
   provenance block: transport, channel, message id, timestamp, sender and
   the message permalink, plus the project name when the channel is bound
   to a project.
6. The bot starts a thread on the message and posts the issue link in it.

## Title shape

The title is the first line with a type indicator:

- a line that already starts with an emoji keeps it (`📖 document the bulb
  mode` files as-is);
- a Conventional Commits prefix is replaced by its emoji: `fix: bulb stays
  dark` files as `🐛 bulb stays dark`, `docs(scope): x` as `📖 x`, `feat!:` as
  `⚠️`;
- anything else gets the configured `intake.discord.title_prefix`, which
  defaults to `✨`.

## Labels

A filed issue carries the `intake.discord.labels` set (or the channel's
override), which defaults to what a fresh owner-filed issue carries in this
hive's practice: `triage/accepted`, `help wanted` and the fresh stage label
`stage/010-actionable`. An issue with those enters the actionable queue at
once instead of parking as untriaged; the acceptance label
(`triage/accepted` unless your project's issue filter says otherwise) is
what admits it to agent work, and `stage/010-actionable` is the stage the
scanner picks work from. Change the set to match your project's
`project.issue_filter.require_labels` when it differs.

## Configuration keys

| Key | Env | Default | Meaning |
|---|---|---|---|
| `intake.discord.enabled` | `HIVE_INTAKE_DISCORD_ENABLED` | off | The switch. Off means no Discord connection is opened. |
| `intake.discord.operators` | `HIVE_INTAKE_DISCORD_OPERATORS` (comma list) | unset | The Discord user ids allowed to file. **Required**: empty keeps the intake off (fail closed). |
| `intake.discord.channels` | unset | unset | The channel bindings, one entry per channel. **Required**. See below. |
| `intake.discord.bot_token_file` | `HIVE_INTAKE_DISCORD_BOT_TOKEN_FILE` | `/data/secrets/intake_discord_bot_token` | The bot token, under `/secrets` or `/data/secrets`. Read through the keystore; never logged. |
| `intake.discord.labels` | unset | `triage/accepted`, `help wanted`, `stage/010-actionable` | The label set a filed issue carries. |
| `intake.discord.title_prefix` | unset | `✨` | The type indicator a title without one gets. |
| `intake.discord.store_file` | unset | `/data/intake/ledger.json` | The filed-message ledger, which makes a retried delivery a no-op. |

Each `intake.discord.channels` entry binds one channel:

| Key | Default | Meaning |
|---|---|---|
| `channel_id` | required | The watched channel, by id. A thread under it is not watched: follow-up discussion in a filing thread never files. |
| `repo` | or `project` | The repository messages file into: `owner/name`, or a bare name (the hive org is the default owner). |
| `project` | or `repo` | `true` binds the channel to the hive's project: messages file into `project.primary_repo` and the issue body records the project. |
| `labels` | `intake.discord.labels` | A per-channel label override. |
| `all_messages` | false | File every operator message, not only the ones that mention the bot. See below. |

Exactly one of `repo` and `project` is required per entry. A hive with no
project block binds channels to repos directly; a one-project hive can bind
every channel with `project: true` and no repo name at all. If a setting is
missing or malformed the intake stays off and one log line names the key,
without values.

No repository, project, channel or user id is baked into the code: every
name comes from this block, so the feature works on any hive, including a
self-hosted single-person hive with one channel and one repo.

## Set up the Discord side

1. Create an application with a bot in the Discord developer portal. Leave
   every privileged intent off for the default (mention) mode. Invite it
   with the `bot` scope and View Channel, Send Messages, Send Messages in
   Threads, Read Message History and Create Public Threads in the intake
   channel.
2. Copy the bot token and put it in a file under `/data/secrets` (or mount
   a Secret under `/secrets`), for example
   `/data/secrets/intake_discord_bot_token`. A plaintext file under
   `/data/secrets` is sealed by the keystore on first read. Never put the
   token in the config file, an env var or the repository.
3. Create the intake channel in your server and copy its id (turn on
   Developer Mode in Discord, then right-click the channel and Copy Channel
   ID).
4. Copy your own Discord user id the same way (right-click your name, Copy
   User ID). That id is the operator allowlist; list every operator the
   hive should trust, one id per entry.
5. Set the config block, for a channel bound to the hive's project:

   ```yaml
   intake:
     discord:
       enabled: true
       operators: ["<your Discord user id>"]
       channels:
         - channel_id: "<the channel id>"
           project: true
   ```

   or bound to one repository directly:

   ```yaml
   intake:
     discord:
       enabled: true
       operators: ["<your Discord user id>"]
       channels:
         - channel_id: "<the channel id>"
           repo: myorg/myrepo
   ```

6. Send a message in the channel that mentions the bot, first line the
   title, rest the body:

   ```
   @Hive Intake fix: bulb mode stays dark
   Steps: switch it on at night and nothing dims.
   ```

   The bot starts a thread on the message with the issue link. Settings are
   re-read every 30 seconds, so no restart is needed; turning the block off
   closes the Discord connection.

## File every message in the channel

The default trigger is a mention, which works with the unprivileged
intents alone: without the Message Content intent Discord sends the text of
a message only when it mentions the bot. A channel bound with
`all_messages: true` files every operator message instead, which is the
whole "type an idea, get an issue" channel; it needs two more things:

1. the Message Content intent toggled on for the application in the Discord
   developer portal (a privileged intent; fine for a private bot, reviewed
   by Discord for large public ones), and
2. a channel dedicated to intake, because every operator message in it
   becomes an issue. Casual chat does not belong there.

## What a filed issue looks like

Filed through the hive's GitHub identity, with the `origin/intake`
provenance label, the configured labels, no assignee, and a body like:

```markdown
Steps: switch it on at night and nothing dims.

---

Filed by the hive's inbound issue intake.

- Transport: discord
- Channel: 200000000000000001
- Message: 700000000000000001
- Sent: 2026-12-18T09:30:00Z
- Sender: discord user 600000000000000001 (operator)
- Link: https://discord.com/channels/500000000000000001/200000000000000001/700000000000000001
- Project: example
```

A message that looks like a password, token or key is refused before
anything leaves the hive, and the thread reply says so; delete the message
and send it again without the secret. An exact-title open issue is reused
rather than duplicated, and a replayed delivery (the same message id, after
a restart or a retry) is a no-op that answers with the first issue.

## Later phases

Not built yet, tracked on #25186:

- voice memo intake through the whisper stage already in the repo, the
  transcript in the body, a one-line summary as the title;
- dedupe before filing: search open issues first and offer to append to one
  instead of filing a twin;
- decision buttons on the filing thread using the existing decide options,
  so needs-human items can be cleared from a phone.
