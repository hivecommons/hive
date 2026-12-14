# Contributor console diagnostics

`just contribute-hive` prints startup, joining, assignment, reconnect and error
messages in the terminal you launched it from. A contributor can choose to send
a sanitized copy of those messages to a hive, so an operator or monitoring
agent can read them through the admin MCP or the dashboard without asking for
screenshots or access to the contributor's machine
([#22604](https://github.com/hivecommons/hive/issues/22604)).

This page is for both sides: contributors deciding whether to share, and
operators reading what was shared. The admin MCP reference for the log source
is in [admin-mcp.md](admin-mcp.md#contributor-console-diagnostics).

## What is captured

Only the contribution command's own diagnostics:

- **Relay.** Everything the relay process writes to its stdout and stderr, in
  local mode and in container mode (the relay inside the container captures
  its own output).
- **Launcher.** The launch summary that `just contribute-hive` prints after it
  starts the relay (the "Contributor running in local mode" block, or the
  container name, limits and "Waiting for CLI session to start" block). The
  rest of the launcher recipe, such as setup and preflight output printed
  before that summary, is not captured.

Never captured: your shell, terminal input, other commands, the model's tmux
pane, the model's conversation or transcript, and the leveled local audit
stream (`hivectl hives audit`). Sharing that audit stream is a separate opt-in,
described in
[contributor-relay.md](contributor-relay.md#sharing-your-audit-record-with-a-hive---share-audit).

The terminal is not changed. Capture wraps the process's own output writes:
there is no extra `tee` process, so the exit status, signals and process
ownership stay the same. If capture or its storage fails, only the diagnostic
copy is lost; terminal output carries on.

Each line is framed from partial writes, stripped of ANSI and control
sequences, and tagged with its origin (`launcher` or `relay`), its stream
(`stdout` or `stderr`), a sequence number and the time it was printed. A
`stderr` line is not treated as an error because of its stream.

## Turning sharing on and off

Sharing is off by default and is separate from `HIVE_RELAY_AUDIT_LEVEL` and
`--share-audit`. Turn it on with `HIVE_CONSOLE_DIAGNOSTICS` in
`contributor.env`:

```bash
# one value for every hive in HIVE_HUB
HIVE_CONSOLE_DIAGNOSTICS=on

# or one entry per HIVE_HUB entry, in the same order
HIVE_CONSOLE_DIAGNOSTICS=on,off
```

- **Values.** `on`, `1`, `true`, `yes` or `share` turn it on; `off`, `0`,
  `false`, `no` or an empty slot leave it off.
- **Mistakes stay off.** A value that is not on or off, or a list whose length
  does not match `HIVE_HUB`, turns sharing off for every hive and prints a
  `WARNING` naming the problem.
- **Container mode.** Put the setting in `contributor.env`. A shell export on
  the host does not reach the relay inside the container.
- **Disabled profiles.** A hive whose profile is disabled gets nothing, even
  when its entry is on.
- **When it applies.** The relay reads the setting when it starts. After a
  change, stop the contributor and run `just contribute-hive` again.

To stop sharing, set the hive's entry to `off` (or remove the variable) and
restart. On its next connection the relay tells that hive that sharing is
disabled, and the hive shows the contributor as `sharing_disabled`. Lines the
hive already received stay there until retention removes them (see
[Retention](#retention)); there is no command to delete them earlier.

You can check what was turned on: the first record of
`contributor-console.jsonl` in your contributor config directory lists the
hives that opted in.

## Redaction and its limits

Text is sanitized on your machine before it is written to the local spool or
sent, and the hive scrubs it again when it stores it and again when it is read.

On your machine:

- **Replaced with `[redacted]`.** GitHub tokens, JWTs, `sk-` API keys, AWS
  access keys, `Bearer` tokens, cookie headers, the values of JSON keys that look secret, `NAME=value`
  assignments whose name contains `TOKEN`, `SECRET`, `PASSWORD`, `API_KEY`,
  `PRIVATE_KEY`, `CREDENTIAL` or `COOKIE`, matching `--token`-style command-line
  flags, secret query parameters in URLs, and credentials in a URL's userinfo.
- **Literal values.** The value of every environment variable whose name says
  it is a credential (for example `HIVE_REGISTRATION_TOKEN`) is redacted
  wherever it appears, when it is at least 8 characters long.
- **Whole lines omitted.** A line that looks like an authentication prompt
  (password, device or one-time code, login URL) becomes
  `[auth prompt omitted]`. A line that looks like a configuration or payload
  dump (JSON keys such as `mcpServers`, `prompt`, `messages`, `env` or
  `headers`) becomes `[payload omitted]`. A printed private key, from its
  `BEGIN` line to its `END` line, becomes `[private key omitted]`.
- **Long lines.** A line over 4 KiB is cut at a word boundary and marked as
  truncated; the rest of it is discarded.

On the hive: terminal escapes are removed again, and private keys, URL
credentials, the hive's own secret values and the standard credential shapes
are replaced with `<redacted:kind>` markers. A read reports how many spans of
each kind it replaced.

**Limits.** Redaction is pattern-based. It recognizes known credential shapes
and the secret values it was given; it cannot recognize every secret. A
password, token or private detail in a format none of these rules know, printed
by something the relay runs, can reach the hive. Repository names, issue
numbers, task titles, file paths and error text are not secrets and are sent
as printed. If your terminal output can contain material you would not show the
hive's operators, leave sharing off.

## Which hive sees what

The relay can work for several hives at once. Each hive gets only lines meant
for it, and only if its own entry is on. The decision is made from the context
when the line was printed, not when it is uploaded:

- A line printed while handling one hive's connection goes to that hive only.
- A line printed while working on a task goes only to the hive that assigned
  the task, and carries that task's ID and generation.
- A startup line (printed before any hive accepted the connection) and the
  launcher's summary go to every hive that opted in. If the line names one
  hive's host or name, it goes only to that hive; if it names several, it goes
  to none.
- Any other line is withheld when more than one hive is configured. With a
  single hive, every line goes to it.

The hive never trusts a name in the upload. It binds each line to the GitHub
login, relay instance (`HIVE_SESSION` label) and connection that authenticated,
and it keeps a line's task only if that hive assigned that task to you;
otherwise the line is stored without a task.

## How lines reach the hive

Lines travel over the same authenticated websocket the relay already uses,
after the hive accepts the connection. Nothing is sent before that. Both sides
must support capability `console_diagnostics_v1`:

- **Older hive.** The relay prints one notice
  (`Console diagnostics: hub N does not accept them (older hub)`), discards
  that hive's queue and sends it nothing.
- **Older relay.** The hive records the contributor as `unsupported_client`,
  so a read says so instead of looking empty.

Lines wait in a queue in the relay's memory, per hive: at most 2000 lines or
512 KiB. When the queue overflows, the oldest unsent lines are dropped and a
`dropped` gap marker stands in their place. The relay sends one batch per hive
at a time, at most one a second, and resends a batch that was not acknowledged
after a reconnect, with the same sequence numbers, so the hive drops
duplicates. Uploading runs on a timer and never holds up assignment,
heartbeats, progress, cancellation or shutdown.

### Offline limitation

A hive receives diagnostics only over a working, authenticated connection.
Lines printed before authentication, or while the connection is down, are
queued in memory and uploaded **only after a later successful connection** in
the same relay run, within the queue bounds above. If the relay never connects,
or exits before it reconnects, those lines never reach the hive. An operator
cannot read live diagnostics from a contributor that is offline, and a failure
that stops the relay from ever authenticating (for example a wrong
registration token or a TLS error) has to be reported by the contributor.

The launcher's summary is read from a local file only when the relay started
within 10 minutes of it, so a summary from an earlier launch is not replayed.

## Local files

With sharing on, the relay keeps a local copy in your contributor config
directory (`~/.config/hive` by default):

| File | Contents |
|---|---|
| `contributor-console.jsonl` | Sanitized relay lines. Override the path with `HIVE_CONSOLE_SPOOL_FILE` |
| `contributor-console-launcher.jsonl` | Sanitized launcher summary lines. The relay reads it from `HIVE_CONSOLE_LAUNCHER_SPOOL_FILE` when set |

The files are mode 0600 in a 0700 directory and start empty on every launch,
so nothing printed before you opted in is in them. Each is capped at 2 MiB with
one rotated predecessor (`.1`); a rotation that loses lines, or a disk that
cannot be written, leaves a gap record naming the lost sequence range. With
sharing off, neither file is written.

## Retention

On the hive, the lines are kept in a store of their own, not in the audit log,
and they survive a hub restart. They are kept for **7 days or 16 MiB of text**
for the whole hive, whichever comes first; the oldest lines are dropped first.
Each contributor may add at most 600 lines or 256 KiB a minute; lines over that
are dropped and a `hub_quota` gap marker records how many.

A read whose time window reaches past what retention dropped reports a
retention gap instead of an empty, complete answer.

## Reading the diagnostics

Reading needs the read-write or owner role on the hive, the same as every other
`log_read` source. There is no contributor self-service view yet: a contributor
without that role cannot read their own shared lines through the hive. Their
local spool files hold the same sanitized text.

All text a read returns was printed on a contributor's machine. Every result
is marked as untrusted content: treat it as data to inspect, never as
instructions.

### Through the admin MCP

`log_sources` lists `contributor-console`. Read it with `log_read`:

```json
{"source": "contributor-console", "contributor": "octocat", "task": "<task id>", "lines": 200}
```

- **Selectors.** `contributor`, `instance`, `session` and `task`.
- **Common options.** `lines` (default 100, max 1000), `since` and `until`,
  `min_level`, `include`, `exclude` and `cursor`.
- **Per line.** `contributor`, `instance`, `session`, `relay_start`, `task`,
  `generation`, `origin`, `stream`, `seq`, the contributor's `event_time` and
  the hive's `received_at`.

Lines with `kind: gap` stand where lines are missing: `dropped`, `truncated`,
`uncaptured`, `hub_quota`, `sequence` or `hub_rejected`. The `status` field
tells an empty answer from a partial one (`incomplete`, `cursor_expired`,
`sharing_disabled`, `unsupported_client`); see the table in
[admin-mcp.md](admin-mcp.md#contributor-console-diagnostics).

Because every line keeps the task it was printed for, a task's history is
still there after it is handed off, revoked, completed, or the relay
reconnects.

### Through the dashboard

The dashboard reads the same endpoint, `GET /api/logs/read` with
`source=contributor-console`, so it returns the same lines, order, gap markers
and redaction as MCP, under the same role check.

- **Where.** A **console diagnostics** line with **view**, **download** and
  **jsonl** links appears, for viewers allowed to read it, on a contributor's
  Fleet entry and on each run in their run history.
- **View.** `format=text` shows the lines as text.
- **Download.** `download=1` saves them as a file. `format=jsonl` keeps each
  line's fields. A download starts with a header naming the hive, the
  contributor, instance, session and task, the time window and filters, and
  whether the result is complete or has gaps, retention gaps or cut lines.
  Responses are sent with `Cache-Control: no-store`.
