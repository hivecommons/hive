# Agent sessions on libghostty: crux-tmux

The agent Manager starts, reads and types into its sessions by running `tmux`.
With `CRUX_SESSION_BACKEND=libghostty` it runs `crux-tmux` instead, which takes
the same command line and keeps the sessions on
[libghostty-vt](libghostty-pilot.md). tmux stays the default.

This covers what the Manager does with sessions: agents on the shared socket,
agents with a uid and socket of their own, dashboard user sessions, the web
terminal's attach, and pluk's `pipe-pane`.

The uids, groups and directories dashboard user sessions run with are in
[dashboard user sessions](dashboard-user-sessions.md).

## Turning it on

1. Build the program and put it on the PATH of the Manager and of every uid
   that owns sessions. It needs libghostty-vt 1.1.0
   ([how CI builds it](../.github/workflows/ci.yml)):

   ```sh
   go build -tags libghostty -o /usr/local/bin/crux-tmux ./cmd/crux-tmux
   ```

2. End the running sessions, then restart with
   `CRUX_SESSION_BACKEND=libghostty` in the environment of the Manager and of
   anything else that attaches to its sessions.

The Manager does not fall back to tmux: if `crux-tmux` is missing, or was built
without the tag, starting a session fails and says why. An unknown value of the
variable is reported by the health check.

Both programs use the same socket paths (`/tmp/tmux-<uid>/<name>`, or under
`TMUX_TMPDIR`). So if a tmux server still holds the socket, crux-tmux refuses to
start rather than run every agent a second time, and the other way round.

## How it works

Like tmux, the first command that creates a session starts a server on the
socket, with that command's environment and uid, and the server exits after its
last session. Killing or restarting the Manager does not touch the sessions.
Each session is also reachable by pluk directly, over its
[control socket](session-control.md).

Both programs take the same pane geometry, applied when the session is
created: 500 columns by 50 rows, the width overridable with
`HIVE_TMUX_PANE_WIDTH` on the process that runs the Manager — a value that is
not a positive integer falls back to the 500-column default. The width is wide
on purpose: the agent CLI truncates its tool-call lines to the pane it sees,
and no capture can recover what was never emitted (the reasoning and the
override's details are in
[tmux history retention](tmux-history-retention.md)).

`crux-tmux list-commands` prints the supported commands and flags. Formats,
options, buffers, `-F` conditionals and error texts follow tmux 3.x as far as
Crux and Hive use them.

## Records

The server writes operational records with `slog` to its stderr: a startup
that failed, sessions created and ended, its own exit, retried accept
failures, non-JSON clients it refused, requests that could not be read,
parsed or answered, and control sockets that never came up. The stream is
filtered by `CRUX_LOG_LEVEL` (warn by default) like `crux` and
`crux-session`, and a repeated accept failure records at most once per 10
seconds per cause.

**`crux-tmux` starts the server with its stderr on `/dev/null`, so the setup
above keeps none of these records**, whatever the level. They surface only
where a host runs `tmuxcompat.Serve` itself and passes `WithLogger` a logger
with somewhere to write. A failed startup is still reported to the client
that tried it, as `server did not start: <cause>`.

The server also counts sessions, commands and accept failures on the
OpenTelemetry global providers ([signals](../runbooks/signals.md)); like the
control sockets' counters, those stay in the process until a host registers a
provider.

## Differences from tmux

- One window with one pane per session. `new-window` and `split-window` are
  unknown commands; `if-shell` needs `-F`; `run-shell`, session groups, control
  mode (`-C`) and `pipe-pane -I` are not supported.
- Targets are exact session names. tmux also accepts prefixes.
- `display-message -p` on a missing target is an error. tmux prints an empty
  line and exits 0.
- Keys while attached are fixed: `C-b d` detaches, `C-b [` or `C-b PageUp`
  scrolls back (`q` returns), `C-b C-b` sends `C-b`. `bind-key` only records
  the binding for `list-keys`. The wheel and drag-to-copy work with
  `mouse on`.
- Each attached client scrolls on its own. In tmux all clients of a pane share
  one position.
- `TERM` is `xterm-256color`, and `TMUX` and `TMUX_PANE` are not set.
- `respawn-pane` drops the scrollback, and a command that cannot start is an
  error (`respawn pane failed: ...`) where tmux exits 0; the session survives
  it only with `remain-on-exit on`, as in tmux.
- Scrollback is bounded by `history-limit` and by 64 MiB per session.
- The socket is mode 0600 (tmux: 0660), and `<socket>.lock` stays behind.

## Tests

`go test ./agent/tmuxcompat` runs the commands against a small fake terminal,
and with `-tags libghostty` against the real one. `TestManagerOnLibghostty` in
`./agent` runs the Manager itself; it is skipped unless a tagged `crux-tmux` is
on PATH.
