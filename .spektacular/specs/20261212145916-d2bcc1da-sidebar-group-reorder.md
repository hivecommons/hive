---
created_date: "2026-12-12"
document_status: final
closed_date: "2026-12-12"
---

# Feature: 20261212145916-d2bcc1da-sidebar-group-reorder

<!--
  OVERVIEW
  A concise 2-3 sentence summary of the feature. Answer three questions:
    1. What is being built?
    2. What problem does it solve?
    3. Who benefits and why does it matter?
  Avoid implementation details — this should be readable by any stakeholder.
-->
## Overview

Each dashboard viewer can arrange the top-level groups of Hive's left sidebar (Dashboard, Collaborate, Agents, Resources, Intelligence, Pull requests, Usage, Troubleshooting, Help, Community and Filters) to suit how they work. They can move groups into any order, and fold away groups they don't need down to just their heading. Today the groups always appear in one fixed order and always fully expanded, so someone who mostly uses Usage or Collaborate has to scroll past groups they rarely open. Moving or folding a group never moves a link into another group, and never hides a page they are on or an item waiting for them, so navigation keeps working as before. The arrangement is remembered in that viewer's browser and is saved, exported, imported and reset together with their existing dashboard layout.

<!--
  REQUIREMENTS
  Specific, testable behaviours the feature must deliver.
  Format: bold title on the checkbox line, detail indented below.
  Rules:
    - Use active voice: "Users can...", "The system must..."
    - Each requirement should be independently verifiable
    - Focus on WHAT, not HOW — avoid prescribing implementation
    - Keep each item atomic — one behaviour per line
-->
## Requirements

- [ ] **Every group can be reordered**
  Users can move any top-level sidebar group (Dashboard, Collaborate, Agents, Resources, Intelligence, Pull requests, Usage, Troubleshooting, Help, Community, Filters) to any position among the groups; no group is pinned.
- [ ] **Groups move whole, links stay put**
  Moving a group moves its heading and all of its contents together, and never adds a link to, or removes a link from, any group.
- [ ] **Group moves change only the sidebar**
  Reordering groups must not change the order of dashboard sections on the main page, the order of links within any group, or the order of agent rows.
- [ ] **Existing link reordering keeps working**
  Users can still reorder links inside the Dashboard group and agent rows exactly as today, and a link drag can never drop a link into a different group.
- [ ] **Pointer drag between groups only**
  Users can drag a group by its grip to a new position; a dragged group can only be dropped between groups, never inside another group's link list.
- [ ] **Keyboard reordering**
  Keyboard users can pick up a group from its grip, move it up or down, drop it, or cancel to restore its original position, and can also move it one step up or down with a single shortcut.
- [ ] **Single-click move controls**
  Users can move a group one position up or down with click-only controls shown on hover or focus; the control that cannot apply (up on the first visible group, down on the last) is disabled.
- [ ] **Moves are announced and keep focus**
  Every pick-up, move, drop and cancel is announced to assistive technology with the group's name and new position, and keyboard focus stays on the moved group's control.
- [ ] **Groups can be collapsed and expanded**
  Users can collapse any group to just its heading and expand it again from the heading; every group starts expanded until the viewer collapses it.
- [ ] **Collapse is accessible and separate from moving**
  The collapse control is reachable and operable by keyboard, exposes its expanded or collapsed state to assistive technology, and toggling it never starts or completes a move.
- [ ] **Collapsed groups do not hide where you are or what waits for you**
  When the page the viewer is on belongs to a collapsed group, that group's heading shows it is active; when a link inside a collapsed group carries a non-zero attention count, the heading shows that something is waiting.
- [ ] **Arrangement is remembered per viewer**
  The group order and collapsed state persist in the viewer's browser across reloads and apply only to that viewer on that browser.
- [ ] **Arrangement is part of the saved layout**
  Group order and collapsed state are included when a layout preset is saved, restored when it is applied, included in layout export, restored on import, and considered when the layout is shown as modified; the skin's "reset to skin" action restores the default group order with every group expanded, since a skin does not set a group arrangement.
- [ ] **Reset restores the default arrangement**
  "Reset layout to default" restores the default group order with every group expanded, and its Undo restores the arrangement from before the reset.
- [ ] **Older and unknown saved data is handled safely**
  A preset or imported layout saved before this feature applies the default group order with every group expanded; unknown or duplicate group entries are ignored, and a group added in a later release appears next to its default neighbour rather than at the end.
- [ ] **Hidden groups keep their place**
  A group that is not shown (because feature flags, maturity level, experience tier, policy or the viewer's own hidden links leave it empty, or Filters has nothing pinned) keeps its saved position and collapsed state, is skipped by keyboard and click moves, and reappears in its saved position when it becomes visible.
- [ ] **Owner layout lock**
  When the skin owner's layout lock is on, viewers cannot reorder groups (grips and move controls are unavailable) but can still collapse and expand them.
- [ ] **Help and documentation describe groups**
  The dashboard's in-page layout help and its user documentation describe how to move groups (by pointer, keyboard and single clicks) and how to collapse and expand them.
- [ ] **Display mode does not save**
  In display/kiosk mode the sidebar shows the saved arrangement but no change made there is persisted.

<!--
  CONSTRAINTS
  Hard boundaries the solution must operate within. These are non-negotiable.
  Format: one bullet point per constraint.
  Examples:
    - Must integrate with the existing authentication system
    - Cannot introduce breaking changes to the public API
    - Must support the current minimum supported runtime versions
  Leave blank if there are no constraints.
-->
## Constraints

- Must target the `v6` release line; the sidebar it changes is the v6 sidebar (its group set and its existing reorder behaviour), not v5's.
- Must extend the dashboard's existing saved-layout system (the one behind presets, export/import, reset with undo, reset to skin and the modified indicator) rather than introduce a separate preference with its own save, reset or export path.
- Must stay compatible with layouts already saved: existing presets and previously exported layout files must keep applying and importing without error.
- Must honour the existing skin-owner layout-lock policy as the single switch that disables viewer reordering.

<!--
  ACCEPTANCE CRITERIA
  The specific, binary conditions that define "done".
  Format: bold title on the checkbox line, verifiable detail indented below.
  Each criterion must be:
    - Independently verifiable (pass/fail, not subjective)
    - Traceable back to a requirement above
    - Testable by someone who didn't write the code
-->
## Acceptance Criteria

- [ ] **Any group to any position**
  For each of the eleven groups, a user can move it to the first and to the last visible position, and after a reload the sidebar shows the groups in the order the user left them.
- [ ] **Group contents unchanged by a move**
  After any sequence of group moves, every group contains exactly the same links, in the same order, as before the moves, and each link opens the same page or action as before.
- [ ] **Main page and agents unaffected**
  After moving groups, the order of sections on the main dashboard and the order of agent rows are identical to before the move.
- [ ] **Link reordering unchanged**
  A user can still reorder Dashboard-group links (and the main dashboard sections follow, as today) and agent rows; dragging a link over another group and releasing leaves that link in its original group.
- [ ] **Group drop lands between groups**
  Releasing a dragged group over the middle of another group's links places it next to that group (directly before or directly after it), never inside it, and no link changes group.
- [ ] **Keyboard pick up, move, drop, cancel**
  Using only the keyboard from a group's grip, a user can pick the group up, move it two positions, and drop it, and the sidebar shows the new order; repeating and pressing Escape instead of dropping leaves the order exactly as it was; the documented single-step shortcut moves the focused group one position.
- [ ] **Click-only moves**
  Using only single clicks (no drag), a user can move a group up and down one position at a time; on the first visible group the "up" control is disabled and on the last visible group the "down" control is disabled.
- [ ] **Announcements and focus**
  With a screen reader running, each pick-up, move, drop and cancel is spoken with the group's name and its new position (for example "Usage, position 3 of 9"), and after each move keyboard focus is on the same group's control that was used.
- [ ] **Collapse and expand**
  Activating a group's heading hides that group's links and leaves its heading visible; activating it again shows the links; on a browser with no saved layout every group is expanded.
- [ ] **Collapse control is accessible and isolated**
  The collapse control can be reached with Tab and toggled with Enter and with Space, and a screen reader reports it as expanded or collapsed; toggling it never changes the group order.
- [ ] **Active page and waiting items on collapsed groups**
  When the page being viewed belongs to a collapsed group, that group's heading is visibly marked as active; when a link inside a collapsed group shows a non-zero attention count, the heading shows a waiting marker, and the marker disappears when the count returns to zero.
- [ ] **Persists per browser only**
  After rearranging and collapsing groups and reloading, the arrangement is unchanged; the same viewer opening the dashboard in a different browser sees the default arrangement.
- [ ] **Presets carry the arrangement**
  After saving a preset, changing group order and collapse, then applying the preset, the group order and collapsed groups match the preset; the layout status shows the preset as modified after a group move or collapse and unmodified once the preset is reapplied.
- [ ] **Export and import carry the arrangement**
  An exported layout file includes the group order and collapsed groups, and importing it on a browser with a different arrangement reproduces the exported arrangement.
- [ ] **Reset and undo**
  "Reset layout to default" shows the groups in the default order, all expanded; choosing Undo on the reset notice restores the exact arrangement from before the reset. With a skin applied and groups moved and collapsed, "Reset to skin" shows the default group order with every group expanded.
- [ ] **Old and malformed layouts**
  Applying a preset, or importing a file, saved before this feature shows the default group order with every group expanded; a file listing an unknown group name or a group twice imports without error, ignoring the unknown entry and the duplicate.
- [ ] **New group slots by default neighbour**
  With a saved arrangement that predates a newly added group, the new group appears directly after the group that precedes it in the default order, not at the end of the sidebar.
- [ ] **Hidden group keeps its place**
  With a group moved to a custom position and collapsed, turning off the feature that fills it (or pinning no filters) hides it; keyboard and click moves of neighbouring groups skip over it; turning the feature back on shows it again in its saved position and still collapsed.
- [ ] **Layout lock**
  With the skin owner's layout lock on, no grip or move control is shown or operable on any group, and the group order cannot be changed by keyboard; groups can still be collapsed and expanded.
- [ ] **Help and documentation**
  The in-page layout help and the user documentation for dashboard layout each explain moving a group by pointer, by keyboard (including the single-step shortcut) and by single clicks, and collapsing and expanding a group.
- [ ] **Display mode**
  In display/kiosk mode the sidebar shows the viewer's saved arrangement, and after leaving display mode and reloading the arrangement is the same as before display mode, whatever was changed while in it.

<!--
  TECHNICAL APPROACH
  High-level technical direction to guide the planning agent. Include:
    - Key architectural decisions already made
    - Preferred patterns or technologies if known
    - Integration points with existing systems
    - Known risks or areas of uncertainty
  Format: one bullet point per direction/steer.
  Leave blank if you want the planner to propose the approach.
-->
## Technical Approach

- Keep the arrangement browser-local, like the rest of the viewer's layout, with no server or API change; the existing server-side sidebar configuration for agent groups is a different thing and stays untouched.
- Model group order and collapsed groups as two more parts of the existing layout snapshot; a snapshot without them means "default".
- Give every sidebar group a stable identity (two groups currently have none), so order and collapse can be saved and restored by name.
- Reuse the dashboard's existing reorder and normalisation patterns: the same grip look and keyboard model as section reordering (Alt+↑/↓ as the single-step shortcut, matching the existing sidebar grips; move buttons revealed on hover or focus), the same live-region announcements, and the same "slot an unknown newcomer next to its default neighbour" rule section order already uses.
- Keep group moves and link moves as separate drag kinds so neither can drop into the other's targets; this is the main guard against links changing group.
- Reuse the existing display-mode switch rather than adding a new one.
- Aim for WCAG 2.2 AA on the new controls (drag alternative, focus visibility, name/role/state).
- Tests: extend the existing static sidebar markup tests (every group has a stable id; default order and group membership unchanged) and add focused script tests run the way the dashboard's existing script tests are, covering order normalisation, snapshot round-trip through preset/export/import/reset, old snapshots, hidden-group skipping, lock and collapse markers.

<!--
  SUCCESS METRICS
  How you will know the feature is working well after delivery. Be specific:
    - Quantitative: "p99 latency < 200ms", "error rate < 0.1%"
    - Behavioural: "users complete the flow without support intervention"
  Format: one bullet point per metric.
  Leave blank if not applicable.
-->
## Success Metrics

- The new focused tests pass in CI and every existing sidebar and layout test passes unchanged on `v6`, with no test removed or loosened to make room for this feature.
- No bug report in the 30 days after the first `v6` release that ships the feature says a link appeared in the wrong group, a link went missing, or a saved preset or exported layout failed to apply.
- An automated accessibility check of the sidebar reports no new violations compared with before the change, and a keyboard-only and screen-reader walkthrough completes every move, cancel and collapse with no pointer.
- No usage metric is set: layout is browser-local and the dashboard does not report how viewers arrange it, so adoption is not measured, deliberately.

<!--
  NON-GOALS
  Explicitly state what this spec does NOT cover. This is as important as
  the requirements — it prevents scope creep and sets clear expectations.
  Format: one bullet point per exclusion.
  Examples:
    - "Mobile support is out of scope (tracked in #456)"
    - "Internationalisation will be addressed in a follow-up spec"
  Leave blank if there are no explicit exclusions to call out.
-->
## Non-Goals

- Moving links from one group to another, or letting viewers create, rename, merge or delete sidebar groups.
- Hiding a whole group from the sidebar; viewers can collapse a group, and can still hide individual section links as today.
- Letting a skin set a default group order or default collapsed groups; skins only gain the layout lock over group reordering.
- Syncing a viewer's group arrangement across browsers or devices, or storing it on the server.
- Changing the default group order or group names.
- Changing how the "All agents" tree inside the Agents group expands and collapses.
