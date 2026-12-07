# Hive Discord bot

An optional Discord bot that lets operators interact with a hive from a Discord
channel — check status, kick, pause, and resume agents — and receive alerts. It
talks to the hive's dashboard API; it does **not** need cluster access.

This is separate from the one-way **`notifications.discord.webhook`** channel
(see [`src/docs/notifications.md`](../src/docs/notifications.md)). The webhook only
pushes alerts; this bot is two-way.

## Setup

1. Create a Discord application and bot at
   <https://discord.com/developers/applications>, and invite it to your server
   with permission to read and send messages in the target channel(s).
2. Install and run:

   ```bash
   cd discord
   npm install
   npm start
   ```

3. Configure via environment variables (required unless noted):

   | Variable | Purpose |
   |----------|---------|
   | `DISCORD_BOT_TOKEN` | Bot token from the Discord developer portal. |
   | `DISCORD_CHANNEL_PRIMARY` | Channel ID the bot listens in for commands. |
   | `DISCORD_CHANNEL_ALERTS` | Optional channel ID for alert posts. |
   | `HIVE_DASHBOARD_URL` | Base URL of the hive dashboard API the bot drives. |
   | `HIVE_METRICS_DIR` | Optional path to the hive metrics dir for local reads. |
   | `HIVE_PROJECT_CONFIG` | Optional path to the project config for agent names/prefix. |
   | `DISCORD_ASK_CHANNEL` | Optional channel ID for the community ask channel (or `discord.ask.channel_id` in the project config). Off when empty — see [Ask channel](#ask-channel) below. |

   The command prefix defaults to `!` and can be overridden with
   `command_prefix` in the project config.

## Commands

Send these in the primary channel (default prefix `!`):

| Command | Aliases | What it does |
|---------|---------|--------------|
| `!status` | `!s`, `!st` | Fleet status summary from the dashboard. |
| `!governor` | | Current governor mode and cadences. |
| `!kick <agent> [prompt]` | `!k <agent>` | Kick an agent (optionally with a prompt). |
| `!scanner <prompt>` | `!sc <prompt>` | Shorthand for `!kick scanner <prompt>`. |
| `!ci-maintainer <prompt>` | `!rv <prompt>` | Shorthand for `!kick ci-maintainer <prompt>`. |
| `!architect <prompt>` | `!ar <prompt>` | Shorthand for `!kick architect <prompt>`. |
| `!outreach <prompt>` | `!ou <prompt>` | Shorthand for `!kick outreach <prompt>`. |
| `!supervisor <prompt>` | `!su <prompt>` | Shorthand for `!kick supervisor <prompt>`. |
| `!pause <agent>` | `!p <agent>` | Pause an agent. |
| `!resume <agent>` | `!r <agent>` | Resume a paused agent. |
| `!help` | `!h`, `!?` | Command usage. |

Unknown agents and unreachable-dashboard conditions are reported back in-channel.

## Ask channel

Set `DISCORD_ASK_CHANNEL` (or `discord.ask.channel_id`) to a channel ID — ideally
a forum channel — to let community members ask product questions there. Each
new post (or message, in a plain text channel) is answered through the
dashboard's ask route, which calls the same `askai.Asker` the Ask Hive
dashboard panel uses: the bot never holds a vendor key. The reply carries the
server's answer, a numbered Sources list, and the server-provided
"AI generated, may be wrong" label, exactly as sent — the bot never rewrites
any of it. A non-OK outcome (rate limited, no cited answer, refused, the
relay disabled) replies with the server's own message and docs link instead.
Follow-up questions inside the same forum thread reuse the conversation
handle the server returned for the first question.

This uses only the gateway intents the bot already requests (`Guilds`,
`GuildMessages`, `MessageContent`); no extra intent is needed to read forum
threads. The ask channel is never added to the operator command channels: no
`!kick`/`!pause`/`!resume` there, and bot authors are always ignored. Leave
`DISCORD_ASK_CHANNEL` unset to keep the feature off — with it off, the bot
does not read or answer anything there.

## Security

The bot token and any dashboard auth token are secrets — supply them via
environment variables, never commit them. The bot only accepts commands
posted in `DISCORD_CHANNEL_PRIMARY` or `DISCORD_CHANNEL_ALERTS`; messages in
any other channel are ignored. Still restrict those channels to operators —
anyone who can post in them can kick, pause, and resume agents.
