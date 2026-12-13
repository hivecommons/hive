# Agent-first GUI

Tracks the RFC for an agent-first front page: users ask by typing or
speaking, and results land on a canvas of composable cards instead of
requiring a hunt through the dashboard. This document records what
ships, the guardrails it keeps, and how the RFC's open questions were
decided ([#23416](https://github.com/hivecommons/hive/issues/23416)).

## What ships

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
  in or resumed. A healthy hive gets no card. The card itself is
  read-only and uses only the closed catalog.
- **One-tap fix actions (#23416).** After the attention pair, the
  health view adds an `action` card per fix it can offer: "Start N
  agents" for stopped agents and "Resume N agents" for paused ones,
  each naming the exact agents (sorted, capped at 50). A tap applies
  nothing: it shows the action and the agent list with Confirm and
  Cancel, and only Confirm calls anything. Confirm calls the endpoint
  the control panel already uses for the same fix, once per agent:
  `POST /api/restart/{agent}` to start (for a stopped session a
  restart is a start) and `POST /api/resume/{agent}` to resume, so the
  owner check and audit are the ones those buttons have. The card
  reports how many succeeded and names any that failed. Agents that
  need login get no one-tap action (login needs the operator's device
  code), and neither do sandboxed agents, which have no session to
  start; both stay on the control panel link. Action cards cannot be
  pinned, because a saved action would act on a stale agent list.
- **Generated CI view (#23503).** Picking the "CI queue by repo"
  suggested prompt fetches `GET /api/canvas/ci` instead of asking chat:
  a `stat` card of total CI runs in the last 24 hours and a table of
  runs per managed repo (busiest first, ties by name, capped at 50
  rows like the attention table). Counts come from the same cached
  workflow-runs listing `GET /api/ci-cost` serves, so a warm cache
  costs no extra GitHub calls; repos whose runs cannot be read are
  named in a `text` card instead of shown as zero. The endpoint
  answers `503` when the hive manages no repos and `502` when no
  repo's runs could be read. Between the stat and the table sits a
  bar `chart` of runs per repo (busiest 20; #23515); the table stays
  because it carries the completed count and the truncation mark. Its
  cards pin like any other.
- **Pin to a saved view.** Any card can be pinned; pinned cards persist
  in the browser's local storage and can be removed again. Sharing a
  saved view beyond the browser is not built yet.
- **Classic dashboard fallback.** `/` is unchanged and linked from the
  canvas page for browsing and audit.

## Component catalog

Cards are plain data with a `type` from a closed, in-house vocabulary
served by the health and CI endpoints:

| Type | Fields | Renders as |
| --- | --- | --- |
| `stat` | label, value, hint | headline number card |
| `table` | title, columns, rows | data table |
| `text` | title, text | answer card |
| `link` | label, url | link card |
| `chart` | title, labels, values, unit, hint | horizontal bar chart drawn as SVG from the numbers only |
| `action` | title, label, text, action, agents | one-tap fix: a button that opens a Confirm step before calling anything |

An `action` carries a verb (`start` or `resume`) and agent names, never
a URL: the page maps the verb to its existing endpoint itself and drops
any other verb, so a component cannot aim a button at another write
path.

A config proposal from `POST /api/chat` renders as a separate diff
card (before → after change with confirm actions), not a catalog
component.

The page renderer drops unknown types and sets every server- or
agent-supplied string with `textContent`, never as HTML. Keeping the
catalog closed and inert is the answer to the RFC's
component-sandboxing question: nothing emitted agent-side can inject
markup or scripts into the page.

## Guardrails

- **Reads are free.** Health and CI components and chat answers are
  read-only.
- **One-tap means one tap to the confirm step.** An `action` card's
  button never writes; the write happens only on its Confirm, through
  the existing control-panel endpoint with its owner check and audit.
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

## RFC decisions

The RFC named three open questions. The owner approved option A on
[#23416](https://github.com/hivecommons/hive/issues/23416):

1. **Catalog, not an external A2UI spec.** The canvas keeps the
   in-house closed catalog above (`stat`, `table`, `text`, `link`,
   `chart`, `action`). No external A2UI version is adopted; a new
   component type is added to the catalog, the page renderer and the
   tests together.
2. **Confirmation policy.** Every agent-initiated write stays
   confirm-before-apply: config proposals through their diff card, and
   one-tap fix actions through their Confirm step. Nothing
   auto-applies.
3. **Scope.** Per-hive: the canvas answers from this hive's own chat
   and status. A hub-level multi-hive canvas is out of scope.

Still future work, noted in the RFC: settings resolution beyond the
per-agent proposals and the two hive-wide fields above, a one-tap
backend switch (the RFC's "switch to agy?", which needs a target
backend chosen first), and sharing saved views beyond the browser. Each
should land as its own change with its own review.
