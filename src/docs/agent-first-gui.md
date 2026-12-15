# Agent-first GUI (RFC phase 1)

Tracks the RFC for an agent-first front page: users ask by typing or
speaking, and results land on a canvas of composable cards instead of
requiring a hunt through the dashboard. This document records what
phase 1 ships, the guardrails it keeps, and how the RFC's open
questions were decided.

## What ships in phase 1

- **`/ask` canvas page.** The ask bar is the primary interface: a text
  input plus a voice button. Voice uses the browser's Web Speech API
  when offered; when it is not, the button disables itself and typing
  always remains available. Suggested prompts from the RFC examples
  (fleet health, CI queue, directory listing) sit under the bar.
- **Existing agent endpoint, not a new one.** Asks go to the same
  `POST /api/chat` Hive Chat already uses, with the same bearer-token
  header, so answers stay grounded in the same scoped snapshots and
  the same audit behaviour. Answers render as cards on the canvas.
- **Generated health view.** On load the page fetches
  `GET /api/canvas/health`, a read-only projection of the current
  status snapshot onto the component catalog: stat cards (agents
  running, stopped, starting, held by schedule, needs-login, paused,
  governor mode) and a table of agents needing attention. This is
  the RFC's "dashboard becomes a generated view" for the health
  case, without an LLM in the loop.
- **Proactive "Needs attention" card (#23502).** When the snapshot shows
  a problem (agents stopped that are not held by schedule, agents
  needing login, paused agents), the health view leads
  with a `text` card titled "Needs attention" stating it in one sentence
  with counts (for example "3 agents stopped, 1 needs login."; each
  agent is counted once, so a stopped agent that needs login or is
  paused is counted only under that reason, and "paused" covers any
  pause, governor, operator or watchdog), followed
  by a `link` card to the dashboard control panel
  (`/#section-agents-section`) where those agents are started, logged
  in or resumed. A healthy hive gets no card. The card itself only
  reads: no auto-apply, and only the closed catalog.
- **One-tap ask on the "Needs attention" card (#23529).** The RFC asks
  for one-tap fix actions on proactive cards. The "Needs attention"
  `text` card carries an optional `ask` field: a prefilled ask string
  and nothing else (no URL, body, agent, section or field), for example
  "Change the agent configuration to fix: 2 agents stopped, 1 needs
  login.". The page renders it as a fixed "Ask Hive to fix it"
  button and, on tap, submits the string through the same `ask()` a
  typed question uses, so it goes to `POST /api/chat` exactly as if the
  owner had typed it. The prefix is worded to match the config-shaped
  check, so for a verified owner with config assist on the ask goes to
  the config-proposal path and the answer comes back as the usual
  proposal card, which still needs Apply (option A on #23416,
  confirm-before-apply). Nothing is applied directly. With config assist
  off, or for a non-owner, the ask gets the ordinary read-only chat
  answer (the agent roster for the stopped or paused agents), and an
  owner also sees the hint to turn config assist on. Only a card with a
  problem carries the ask, and pinned copies drop the button because
  their ask describes an older snapshot.
- **Generated CI view (#23503).** Picking the "CI queue by repo"
  suggested prompt fetches `GET /api/canvas/ci` instead of asking chat:
  a `stat` card of total CI runs in the last 24 hours and a table of
  runs per managed repo (busiest first, ties by name, capped at 50
  rows like the attention table). Counts come from the same cached
  workflow-runs listing `GET /api/ci-cost` serves, so a warm cache
  costs no extra GitHub calls; repos whose runs cannot be read are
  named in a `text` card instead of shown as zero. The endpoint
  answers `503` when the hive manages no repos and `502` when no
  repo's runs could be read. The view also carries a `chart` card of
  runs per readable repo, busiest first, one bar per repo up to 20
  bars (the hint then reads "busiest 20 of 35 repos"). The table stays
  for the completed count and the truncation mark the chart does not
  show. Its cards pin like any other.
- **Pin to a saved view.** Any card can be pinned; pinned cards persist
  in the browser's local storage and can be removed again. Sharing a
  saved view beyond the browser is not in phase 1.
- **Classic dashboard fallback.** `/` is unchanged and linked from the
  canvas page for browsing and audit.

## Component catalog (phase-1 A2UI slice)

Cards are plain data with a `type` from a closed vocabulary served by
the health and CI endpoints:

| Type | Fields | Renders as |
| --- | --- | --- |
| `stat` | label, value, hint | headline number card |
| `table` | title, columns, rows | data table |
| `text` | title, text, ask | answer card; an optional `ask` adds a one-tap button that submits that ask to chat |
| `link` | label, url | link card |
| `chart` | title, unit, labels, values, hint | bar chart |
| `log` | title, lines, hint | scrollable monospace log block (capped server-side at 200 lines) |
| `form` | title, fields, submit_label, ask_template, hint | ask-builder form; submitting composes an ask string and sends it to `POST /api/chat` (never posts to a config endpoint) |

A config proposal from `POST /api/chat` renders as a separate diff
card (before → after change with confirm actions), not a catalog
component.

The page renderer drops unknown types and sets every server- or
agent-supplied string with `textContent`, never as HTML. Keeping the
catalog closed and inert is the phase-1 answer to the RFC's
component-sandboxing question: nothing emitted agent-side can inject
markup or scripts into the page.

## Guardrails

- **Reads are free.** Health and CI components and chat answers are
  read-only.
- **Writes confirm.** A config-shaped ask produces a proposal card
  showing the exact before → after change, the affected agent, the
  field, and the effect. Nothing applies on typing or speaking; the
  owner must press Apply, which goes through the same checked config
  endpoint and proposal token the dashboard chat card uses. Dismiss
  declines the proposal server-side.
- **Hive-wide settings by intent.** Besides one agent field, a proposal
  may set one of two hive-wide fields
  ([#23516](https://github.com/hivecommons/hive/issues/23516)):
  `governor.explain_mode` (`off`, `brief`, `full`, or empty to clear the
  hive default), applied through `PUT /api/config/governor/general-advanced`,
  and `backends.deny` (the whole deny list), applied through
  `PUT /api/config/backends` with the allow list unchanged. The card shows
  the exact before and after values from the stored proposal and the
  blast radius: the agents without their own `explain_mode`, or the
  agents whose current backend the new deny list refuses. Apply, Undo,
  TTL, rate limits, per-user caps, owner check and audit are the same as
  for an agent proposal. Every other `governor.*` or `backends.*` field
  is refused; `backends.allow` is left out on purpose, because one
  proposal could redirect placements for every agent.
- **No secrets in components.** The health projection carries only
  agent name, state, backend and model — the same fields the status
  summary already serves. The CI projection carries only repo names
  and run counts. Proposal cards carry field names and values
  from the checked proposal, as the existing chat card does.
- **Same authentication.** `/ask`, `/api/canvas/health` and
  `/api/canvas/ci` register on the dashboard mux behind the same
  authentication as the rest of the dashboard. RBAC therefore matches the API, as the RFC requires.

## Decisions

The RFC names three open questions. The owner approved option A on
[#23416](https://github.com/hivecommons/hive/issues/23416), so each is
now decided:

1. **A2UI version.** Option A: keep the in-house closed catalog
   (`stat`, `table`, `text`, `link`, `chart`, `log`, `form`) and add new types to it,
   rather than adopt an external A2UI spec.
2. **Confirmation policy.** Option A: every write confirms through the
   proposal card. Nothing auto-applies.
3. **Scope.** Option A: per-hive. The canvas answers from this hive's
   own chat and status. Hub-level multi-hive scope is out of scope for
   now.

Also future work, noted in the RFC: one-tap fix actions on other
proactive cards (the "Needs attention" card has one since #23529), settings resolution beyond the
per-agent proposals and the two hive-wide fields above, and hub-level
scope. Each should land as its own phase with its own review.
