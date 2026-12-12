# Agent-first GUI (RFC phase 1)

Tracks the RFC for an agent-first front page: users ask by typing or
speaking, and results land on a canvas of composable cards instead of
requiring a hunt through the dashboard. This document records what
phase 1 ships, the guardrails it keeps, and the RFC questions it
deliberately leaves open for maintainers.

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
- **Pin to a saved view.** Any card can be pinned; pinned cards persist
  in the browser's local storage and can be removed again. Sharing a
  saved view beyond the browser is not in phase 1.
- **Classic dashboard fallback.** `/` is unchanged and linked from the
  canvas page for browsing and audit.

## Component catalog (phase-1 A2UI slice)

Cards are plain data with a `type` from a closed vocabulary served by
the new health endpoint:

| Type | Fields | Renders as |
| --- | --- | --- |
| `stat` | label, value, hint | headline number card |
| `table` | title, columns, rows | data table |
| `text` | title, text | answer card |
| `link` | label, url | link card |

A config proposal from `POST /api/chat` renders as a separate diff
card (before → after change with confirm actions), not a catalog
component.

The page renderer drops unknown types and sets every server- or
agent-supplied string with `textContent`, never as HTML. Keeping the
catalog closed and inert is the phase-1 answer to the RFC's
component-sandboxing question: nothing emitted agent-side can inject
markup or scripts into the page.

## Guardrails

- **Reads are free.** Health components and chat answers are read-only.
- **Writes confirm.** A config-shaped ask produces a proposal card
  showing the exact before → after change, the affected agent, the
  field, and the effect. Nothing applies on typing or speaking; the
  owner must press Apply, which goes through the same checked config
  endpoint and proposal token the dashboard chat card uses. Dismiss
  declines the proposal server-side.
- **No secrets in components.** The health projection carries only
  agent name, state, backend and model — the same fields the status
  summary already serves. Proposal cards carry field names and values
  from the checked proposal, as the existing chat card does.
- **Same authentication.** `/ask` and `/api/canvas/health` register on
  the dashboard mux behind the same authentication as the rest of the
  dashboard. RBAC therefore matches the API, as the RFC requires.

## Open questions left for maintainers

The RFC names three open questions; phase 1 does not settle them:

1. **A2UI version to adopt.** Phase 1 uses a local closed catalog
   (`stat`, `table`, `text`, `link`) rather than an external
   A2UI spec, whose version and sandboxing model need a maintainer
   decision before generated components beyond this catalog are
   rendered.
2. **Confirmation policy.** Phase 1 confirms every write through the
   existing proposal card. Which classes of action may auto-apply
   (if any) is undecided.
3. **Scope.** Phase 1 is per-hive: the canvas answers from this hive's
   own chat and status. A hub-level multi-hive scope is future work.

Also future work, noted in the RFC: charts generated on the fly,
settings resolution beyond the existing per-agent config proposals
(e.g. governor/backends fields), and proactive anomaly cards. Each
should land as its own phase with its own review.
