---
created_date: "2026-12-13"
document_status: final
closed_date: "2026-12-13"
---

# Plan: 20261212145916-d2bcc1da-sidebar-group-reorder

<!-- Metadata -->
<!-- Created: 2026-12-13T01:47:29Z -->
<!-- Commit: 9ebcb338d -->
<!-- Branch: hive-session/71da486976e0 (planned against origin/v6 a7e30b42f) -->
<!-- Repository: hivecommons/hive -->

## Overview

Each dashboard viewer on the `v6` line can rearrange the top-level groups of Hive's left sidebar: move any group (heading and links together) by drag, keyboard or single clicks, and collapse groups they don't need down to their heading, with collapsed headings still showing the current page and anything waiting. Today the groups have a fixed order and are always expanded, so people who mostly use, say, Usage or Collaborate scroll past groups they rarely open. The arrangement is stored per browser inside the existing layout snapshot, so presets, export/import, reset with Undo, "Reset to skin" and the "(modified)" status cover it, while links never change group and the owner's layout lock disables moving.

## Conventions

The spek knowledge store holds no conventions for `hive`. The conventions below are the repository's own scoped knowledge entries (`src/docs/knowledge/` on `v6`) whose `scope.paths` cover the files this feature touches.

- **Changelog fragment exemptions (`changelog-fragment-exemptions`)** — the static-src change is user-visible, so it needs `changelog.d/added-<slug>.md` at the repository root (never `src/changelog.d/`) with a single `- ` bullet; `*_test.go` and `src/docs/` edits are exempt.
- **Docs citation guard (`docs-citation-guard`)** — editing dashboard `static/` triggers the citation guard in `changelog-fragment-guard`; never hand-edit `src/docs` file:line citations, and run the repository's citation fixer only if CI reports drift.
- **CI is the verdict (`ci-is-the-verdict`)** — the tests this plan adds are written and pushed, never run locally; failures are fixed from the CI job logs.
- **Agent-pane test-suite hazard (`agent-pane-test-suite-hazard`)** — `pkg/dashboard` tests manage real processes; implementers must not run them inside an agent pane, even for a single package.
- **Dashboard feature flags (`dashboard-feature-flags`)** — `dashboard.experiment_lab` (plus ACMM level) gates the Experiment Lab link in Intelligence, one of the visibility sources the hidden-group logic must respect.

Deliberately not applied: `go-workspace-two-modules` (no Crux module change), `trusted-scripts-tree-repin`, `techdocs-assessment-*` and `what-a-hive-deployment-looks-like` (unrelated surfaces).

## Architecture & Design Decisions

**Shape.**
- **Where it lives.** All the work is in the `hive` repo, in the v6 dashboard front end. On `v6`, `src/pkg/dashboard/static/index.html` is generated from `src/pkg/dashboard/static-src/**`, so every change is made in static-src and the page is regenerated with the repository's dashboard generation target in the same commit.
- **New module.** The logic goes in one new self-contained script, `static-src/js/nav-groups.js`, listed in `static-src/manifest.txt` straight after `js/layout.js`. It has two layers:
  - **Pure core:** order and collapsed-state normalisation, "move one visible position", visibility tests, and attention and active detection. It takes plain data and the default order as arguments, so it can be unit-tested by loading the whole file in Node.
  - **DOM layer:**
    - At runtime it adds a grip, a heading toggle and Move up / Move down buttons to each `.oc-nav-group` heading.
    - It moves group nodes inside `#oc-sidebar`, always inserting them before `#system-gauges`.
    - It shows collapse with a class.
    - It keeps the heading state current: empty groups hidden, buttons disabled at the ends, and the active and waiting markers.
- **Snapshot fields.** The existing layout snapshot in `static-src/js/layout.js` gains two fields, `navGroupOrder` (an array of group ids) and `navGroupsCollapsed` (a map from group id to true). Each is stored under its own localStorage key, `hive.dashboard.navGroupOrder` and `hive.dashboard.navGroupsCollapsed`. Snapshot, normalize, equals, apply and reset handle them, so presets, export/import, Reset layout (with Undo), Reset to skin and the "(modified)" indicator cover the arrangement through their existing paths (spec constraint: extend the existing saved-layout system).

![Sidebar group heading controls: grip, heading toggle, move buttons, collapsed markers and the between-groups drop indicator](images/sidebar-group-controls-mockup.svg)

**Key decisions and trade-offs.**
- **Ids.** Group identity is the element `id`. Resources and Intelligence gain `resources-nav-group` and `intelligence-nav-group` in `static-src/html/sidebar.html`.
- **Default order.** The default order is read from the static markup when the page loads, before any saved order is applied. There is no second hand-maintained list to drift from the HTML.
- **Normalisation.** It uses the same rules as section order: unknown or duplicate ids are dropped, and a missing id is placed after its nearest preceding default neighbour (or before its next one). An absent or invalid field normalises to the full default order with nothing collapsed, so old presets, old exports, the skin's baseline snapshot and the default snapshot all compare equal to an untouched sidebar. "Reset to skin" therefore restores the default arrangement, as the spec says, because skins (`static-src/js/skins.js`) never supply nav fields.
- **Snapshot version.** `DASHBOARD_LAYOUT_SNAPSHOT_VERSION` stays `1`. The fields are additive, older builds already drop unknown keys, and this keeps presets and exports compatible both ways (spec constraint).
- **Pinned label markup.**
  - The static `<div class="oc-nav-label">Name</div>` stays byte-identical, because four existing tests pin it. The new buttons are added inside it at runtime, the way the existing link grips are injected.
  - The heading toggle is a real `<button aria-expanded>`, and so are the grip and the move buttons. None of them is an `.oc-nav-item`, so they don't count as links, don't close the mobile drawer, and are ignored by the link-parsing tests.
- **Collapse.** It is a class (`oc-nav-group--collapsed`) that hides everything in the group except the heading. It never uses `hidden` or inline `display`, because those are already owned by `dashboardSortSidebar`, `hfRenderPinned` and `applyACMMVisibility`, and the ACMM code rewrites inline display on every SSE frame.

**Drag, keyboard and lock.**
- **Separate drag kinds.** Group drag has its own state variable. Its `dragover` and `drop` handlers on `#oc-sidebar` do nothing unless a group drag is in progress, and the existing link and agent handlers already ignore drags that aren't their own. A link therefore can't land in another group, and a group can only land between groups: the drop slot is computed from the midpoints of the visible groups.
- **Keyboard model.** It mirrors the section cards: Space or Enter picks up and drops, ↑/↓ move one *visible* position, Escape restores the starting order, and Alt+↑/↓ is the single-step shortcut used by the existing sidebar grips. Focus stays on the grip, and every step is announced through the existing `#dashboard-layout-live` region with the group's name and its position among visible groups.
- **Click alternative.** The Move up / Move down buttons perform the same single move without dragging (WCAG 2.2 SC 2.5.7).
- **Why DOM moves.** Groups are moved in the DOM rather than with CSS `order`, so tab order and screen-reader order match what the viewer sees.

![Keyboard reorder flow for a sidebar group](images/group-keyboard-reorder-flow.svg)

**Refresh, lock and display mode.**
- **When nodes move.** Group order is applied to the DOM only at start-up, on a viewer move, on snapshot apply and on reset, and only when it differs from the current order. Moving nodes on every status frame would blur focus mid-move.
- **Heading refresh.** A cheap, idempotent heading-state refresh runs on two triggers:
  - at the end of `dashboardSortSidebar`, which already runs on every status frame, behind a `typeof` guard so the existing Go+node harness keeps working;
  - from a `MutationObserver` on `#oc-sidebar`, filtered to `class`, `hidden`, `style` and `data-zero`, so badge, active-link and visibility changes from any code path update the markers at once.
- **Hidden groups.** A group counts as hidden when it carries `hidden`, is `display:none`, or (except Agents, which is always shown) has no visible link. That covers feature flags, ACMM, experience layers, viewer hiding and an empty Filters group. Such a group keeps its stored position and collapsed state, and is skipped by moves and position counts.
- **Lock.** It is enforced in two places: the existing `body.dashboard-layout-locked` CSS rule hides the group grip and move buttons, and every group-move handler checks the class. Collapse stays available.
- **Display mode.** Writes are skipped in display mode, using the same `hiveDisplayMode()` guard as `dashboardLayoutWrite`.

**Why this direction beats the alternatives.** It is:
- testable as a unit through a self-contained module, which inline one-liners in `layout.js` are not;
- covered by every existing layout feature for free through the snapshot whitelist, where reusing the opaque `extras` passthrough would not;
- accessible by construction, through real DOM order and real buttons, unlike visual-only CSS ordering;
- safe against the existing markup-pinning tests and the per-frame visibility code.

Evidence and the rejected options are in [research.md § Alternatives considered and rejected](research.md#alternatives-considered-and-rejected).

**Conventions applied.**
- Changelog fragment rule: root `changelog.d/`, a single `- ` bullet.
- Docs citation guard: dashboard `static/` edits trigger it, and `--fix` is run only when CI reports drift.
- CI-is-the-verdict and the agent-pane test hazard: no local dashboard test runs.
- Dashboard feature flags: the Experiment Lab link stays gated, which affects Intelligence-group visibility.

## Component Breakdown

- **Nav-group order core (new, part of the nav-groups module).** Owns the pure rules, with no DOM access:
  - normalising a stored group order against the default order: drop unknown and duplicate ids, place missing ids next to their default neighbour, and treat an absent or invalid value as the default;
  - normalising the collapsed-groups map;
  - computing a "move one visible position" result that skips hidden groups;
  - giving a group's position among the visible groups, for announcements.

  The heading controller, the snapshot integration and the unit tests all call it.
- **Nav-group heading controller (new, part of the nav-groups module).** Owns the runtime controls on every sidebar group heading:
  - the group grip;
  - the heading toggle, a button with expanded/collapsed state;
  - the Move up / Move down buttons.

  It captures the default group order from the page as it loads. It applies a given order by moving group nodes, only when the order differs, so focus is never disturbed needlessly. It applies collapsed state with a class. It keeps the heading state current through an idempotent refresh:
  - hides empty groups;
  - disables the move buttons at the ends;
  - shows the active and waiting markers, and puts them in the toggle's accessible name.

  It reads the order and collapsed-state rules from the order core and saves through the layout store, honouring the layout lock and display mode.
- **Nav-group drag and keyboard interaction (new, part of the nav-groups module).** Owns the group-level pointer drag (a drag state of its own, a between-groups drop indicator, drop slots from the midpoints of visible groups) and the keyboard model on the grip: pick up and drop, arrow moves, Escape cancel, blur commits, and the Alt+↑/↓ single step. It announces each step through the dashboard's existing layout live region and uses the order core for every move. It runs side by side with the existing link and agent drag handlers, which already ignore drags they didn't start.
- **Dashboard layout store (existing, changed).** The existing per-browser layout snapshot system now also carries group order and collapsed groups:
  - snapshot, normalise, compare and apply all include the two new fields, with defaults when they are absent;
  - "Reset layout to default" clears them, and its confirmation wording mentions them;
  - Undo, presets, export/import, "Reset to skin" and the "(modified)" indicator inherit them without changes of their own.

  It calls into the order core and the heading controller behind `typeof` guards, so the existing harnesses that load only layout functions keep working. Its per-frame sidebar sort also triggers the heading refresh.
- **Sidebar markup (existing, changed).** Resources and Intelligence gain stable group ids. The static heading markup and the default group order are otherwise unchanged.
- **Sidebar and lock styles (existing, changed).** New rules cover the heading controls, using design tokens and the existing grip gutter, not raw sizes or colours:
  - grip and move buttons shown on hover or focus, and always on touch;
  - the toggle chevron;
  - the collapsed state;
  - the active and waiting markers;
  - the between-groups drop indicator;
  - the hidden-empty state.

  The layout-lock rule also hides the group grip and move buttons.
- **Skin layout sync (existing, unchanged).** It keeps supplying a baseline snapshot with no nav fields. Normalisation turns those into the default arrangement, which is what makes "Reset to skin" restore the default group order. It is listed here only to record that it deliberately needs no change.
- **In-page help and user documentation (existing, changed).** The FAQ answer on reordering, hiding and resetting, and the dashboard layout, glossary and UI-map docs, describe moving groups (by pointer, keyboard including Alt+↑/↓, and click), collapsing them, and how both are saved with the layout. The skins format doc notes that skins can't set group order.
- **Tests (new and changed).**
  - A Node unit suite loads the nav-groups module whole and exercises the order core and the heading controller against a fake DOM.
  - A Go static test pins the markup and wiring contracts: group ids, the manifest entry, the unchanged label markup, the snapshot fields in the layout store, and the lock rule.
  - A Go-driven Node harness exercises the snapshot round trip across save, apply, export/import, reset and Undo.
  - Existing markup-pinning tests stay untouched.

## Data Structures & Interfaces

**Layout snapshot (existing, extended).** This is the per-browser layout document behind presets, export/import, reset with Undo, "Reset to skin" and the "(modified)" comparison. It gains two additive fields. The snapshot version stays `1`.

```js
LayoutSnapshot = {
  v: 1,
  layout, collapsed, hidden, extras, spans, regions, widgets,   // unchanged
  navGroupOrder: GroupId[],                 // NEW: every known group id, in display order
  navGroupsCollapsed: { [GroupId]: true }   // NEW: collapsed groups only
}
GroupId = string   // the sidebar group element id, e.g. "usage-nav-group"
```

Normalisation is the contract every consumer relies on:
- **Order:** an absent, non-array or empty `navGroupOrder` becomes the full default order. Unknown and duplicate ids are dropped, and missing ids are placed by their default neighbour.
- **Collapsed:** an absent or non-object `navGroupsCollapsed` becomes `{}`, and only known ids with a true value are kept.

So the default snapshot, a skin's baseline snapshot, pre-feature presets and pre-feature exports all compare equal to an untouched sidebar. Exports from this build imported into an older build simply lose the two fields.

**Browser storage (new keys).** The live arrangement is kept under two localStorage keys, written only when not in display mode, removed by "Reset layout to default" and rewritten by snapshot apply:
- `hive.dashboard.navGroupOrder`: a JSON array of group ids.
- `hive.dashboard.navGroupsCollapsed`: a JSON object mapping group id to true.

The names use "navGroup" so they don't collide with the agent-tree keys (`hive-sidebar-collapsed`, `hive-agent-tree-collapsed`) or the Sessions key (`hive.sessions.collapsedGroups`).

**Nav-groups module interface (new).** These are the functions the layout store, the tests and the dispatcher call. They are global function declarations, the same pattern the other static-src scripts use.

```js
// Pure core: no DOM access, defaults passed in
navGroupsNormalizeOrder(saved, defaultOrder)            -> GroupId[]
navGroupsNormalizeCollapsed(saved, defaultOrder)        -> { [GroupId]: true }
navGroupsMoveVisible(order, id, delta, visibleIds)      -> GroupId[]   // ±1 visible step; unchanged at an end
navGroupsVisiblePosition(order, id, visibleIds)         -> { index, total }

// DOM and storage layer
navGroupsDefaultOrder()          -> GroupId[]   // captured from the static markup once, at load
navGroupsCurrentOrder()          -> GroupId[]   // normalised, from storage
navGroupsCurrentCollapsed()      -> { [GroupId]: true }
navGroupsApply(order, collapsed) -> void        // moves nodes only if they differ; sets the collapse class
navGroupsWrite(order, collapsed) -> void        // persists; no-op in display mode
navGroupsRefresh()               -> void        // idempotent heading state: empty, end buttons, markers
navGroupsIsLocked()              -> boolean     // body.dashboard-layout-locked
// Dispatcher actions (data-action), each taking the clicked element:
toggleNavGroupCollapsed(el), moveNavGroupUp(el), moveNavGroupDown(el)
```

**Markup contract (runtime-injected, inside the existing heading).**
- **Group grip:** a `button` that is draggable, has a "Move <Group> group" label and `aria-pressed`.
- **Heading toggle:** a `button` with `aria-expanded`. It holds the label text and a chevron, and its accessible name adds "contains the current page" or "items waiting" when those markers are shown.
- **Move buttons:** Move up and Move down `button`s, labelled "Move <Group> group up/down", disabled at the visible ends.
- **Group state classes:** `oc-nav-group--collapsed`, `oc-nav-group--empty`, `oc-nav-group--active-inside` and `oc-nav-group--attention`, set on the group element.
- **Attention opt-in:** a badge counts as an attention signal when it is `.oc-nav-count--waiting` or carries `data-nav-attention` (added statically to the Inbox badge).

None of the injected controls are `.oc-nav-item`, and none carry inline handlers or inline styles.

No server-side types, API payloads or Go structs change.

## Implementation Detail

**A new module boundary in the dashboard front end.**
- **Current shape.** Today all layout behaviour lives in one script of dense, one-line functions, which only a Go-driven Node harness exercises.
- **New script.** This plan adds the first self-contained layout companion script, the nav-groups module. Its file reads top to bottom as:
  1. a short header comment with scope and invariants;
  2. the pure core;
  3. storage;
  4. DOM application and refresh;
  5. interaction (drag, keyboard, buttons);
  6. a single start-up hook.
- **Formatting.** Functions are written multi-line, in the form the repository's Node test helpers expect, so the module can be loaded whole in a `vm` context. That follows the existing skin scripts' test pattern.
- **Why it is copyable.** A developer can read the group feature in one place. The layout store keeps its existing style and only gains a handful of guarded calls into the module.

**Patterns followed rather than invented.**
- **Normalisation.** Order normalisation copies the section-order rule exactly: whitelist known ids, drop duplicates, place newcomers by their default neighbour. That keeps the two orders behaving the same.
- **Keyboard and announcements.** They follow the section-card model (pick up, move, drop, cancel, live-region messages) and the sidebar grips' Alt+↑/↓ shortcut.
- **Runtime-injected controls.** They follow how link grips and hide toggles are added today: idempotently, keyed by an "already present" check, and with no inline handlers. Clicks go through the existing `data-action` dispatcher.
- **Lock and display mode.** They reuse the existing body class and the existing display-mode guard.
- **Styles.** They use design tokens and the existing grip gutter variable. New selectors go in their own rules, so the exact selector lists pinned by the indentation test stay byte-identical.

**New patterns introduced.**
- **Idempotent state refresh driven by observation.** One function derives every heading's presentation from the DOM: hidden-empty, end-button disabling, active and waiting markers, and the accessible name. It writes only what changed, and it runs from a coalesced `MutationObserver` as well as the existing per-frame sort. This avoids threading calls through the many functions that set active links, badges and visibility, and because writes are idempotent the observer can't loop.
- **One visibility definition.** Whether a group is "visible" is decided in one place and used by moves, position announcements, the end-button state and hidden-empty styling, so they can never disagree.
- **Default order taken from markup.** The default group order is read once from the static page, before any saved order is applied, rather than declared as a second list. A newly added group needs only its markup (with an id) to become reorderable and to slot in by its neighbour.
- **Drag isolation by state, not by DOM scope.** Group drag uses its own state variable on the sidebar container and ignores drag events it didn't start, matching how the existing link and agent drags already behave. Neither kind can accept the other's drops.

**Code-structure UX after the change.**
- **Static page.** The sidebar markup looks as it does today, plus two new group ids and one attention attribute on the Inbox badge. The heading controls exist only at runtime, so the markup tests and readers of the sidebar source see no new noise.
- **Layout store.** It reads as before, with two more fields in each snapshot function and reset clearing two more keys.
- **Generated page.** It is regenerated from the sources, never edited by hand.

## Dependencies

- **The `v6` branch of hivecommons/hive (planning dependency; must be the base).** All research was done against `origin/v6` at `a7e30b42f`. Implementation must branch from current `v6`, not from the v5 session branch this plan was written on. If `v6` has since moved the dashboard layout, sidebar or skin scripts, the implementer re-checks the anchors in the plan's context document before editing.
- **Dashboard static-source generation (internal tooling; no change).** The generated dashboard page is rebuilt from its sources with the repository's dashboard generation target. The generated-artifact parity test and the "every manifest file is used" test must pass with the new module listed.
- **Dashboard layout store (internal; changed by this plan).** It provides the layout snapshot, presets, export/import, reset with Undo, the "(modified)" indicator, the lock body class and the display-mode write guard. It gains the two nav-group fields.
- **Skin layout sync (internal; no change).** It supplies the skin baseline snapshot (with no nav fields) and the `lock_layout` flag through the existing skins payload. The plan relies on it staying unchanged.
- **Experience layers, ACMM visibility, feature flags and pinned filters (internal; no change).** They are the sources of link and group visibility that the hidden-group logic reads (`dashboard.experiment_lab` per the dashboard feature-flags knowledge entry). They are read through the DOM only.
- **Dashboard event dispatcher (internal; no change).** It routes `data-action` clicks and keys to global functions. The CSP forbids inline handlers, so all new controls go through it.
- **Dashboard live region and `dashboardLayoutAnnounce` (internal; no change).** They provide the screen-reader announcements for moves.
- **Existing Go test helpers and Node test patterns (internal; reused).** These are the page loader, the brace-matching JS function extractor, the sidebar group parser, the Go+node layout harness and the node:test + `vm` loading pattern. No change except new tests that use them.
- **CI workflows (no change).** The Go dashboard test lanes, which have Node 22 so node-gated Go tests execute, and the CI Node run over the dashboard's script tests pick the new tests up automatically. The dashboard inline-JS lint, the CSP and style ratchets, and the changelog-fragment guard gate the change.
- **External libraries:** none added. No new npm, Go module or browser API dependency is introduced; `MutationObserver` and HTML5 drag-and-drop are already used in the dashboard.
- **Upstream specs and plans:** none. This is the first spec and plan in this project's store.
- **Design documents this plan was built on:** none. The spec carries no design references.

## Testing Approach

**Strategy.** The behaviour lives in browser JavaScript, so most coverage goes where the logic is pure. Static tests pin the contracts other code relies on, and a small number of DOM-level tests run against fakes. Everything runs in CI only, per the repository's CI-is-the-verdict and agent-pane-hazard knowledge entries. Nothing is run locally.

- **Unit tests (most coverage) on the nav-group order core.** These follow the existing pattern: a Node `node:test` suite loads the new module whole into a `vm` context. They guarantee:
  - normalisation drops unknown and duplicate ids, places a newly added group next to its default neighbour, and turns absent, garbage or empty input into the full default order;
  - collapsed-state normalisation keeps only known ids;
  - a visible-step move skips hidden groups and does nothing at either end;
  - visible positions ("3 of 9") count only visible groups.

  These are the rules every requirement about order, old data and hidden groups depends on.
- **DOM-level tests on the heading controller and interaction, against a fake DOM in the same suite.** They guarantee:
  - **order and contents:** applying an order moves whole group nodes before the gauges block, never changes any group's links, and does nothing when the order already matches;
  - **collapse:** collapsing toggles only the class and `aria-expanded`;
  - **markers:** the active marker follows the active link into a collapsed group; the waiting marker lights only for visible, non-zero attention badges and clears at zero; totals never light it;
  - **hidden-empty and end buttons:** follow visibility;
  - **keyboard:** pick-up, move, drop, Escape and blur behave as the flow chart describes, and every step is announced with name and position;
  - **lock:** with the lock class set, every move path is a no-op but collapse still works;
  - **display mode:** writes are skipped.
- **Snapshot contract tests, run through a Go-driven Node harness on the real layout-store functions.** These extend the existing pattern that already exercises apply, reset and sidebar sort. They guarantee:
  - **round trips:** the two new fields survive snapshot, normalise and apply, preset save/apply, and export/import;
  - **comparison:** a group move or collapse makes the layout read as modified, and re-applying clears it;
  - **reset and Undo:** "Reset layout to default" restores the default with nothing collapsed, and Undo restores the prior arrangement;
  - **skins:** a skin baseline with no nav fields equals an untouched sidebar, so "Reset to skin" gives the default arrangement;
  - **old snapshots:** a pre-feature preset or export applies the default arrangement without error.

  The existing harness must keep passing unchanged. The new calls from the layout store are `typeof`-guarded for exactly this reason.
- **Static contract tests in Go**, following the existing static-markup tests. They pin:
  - **markup:** every sidebar group has a stable id; the static heading markup and default group order are unchanged; the new module is in the generation manifest;
  - **wiring:** the layout store's snapshot, normalise, compare and reset reference both fields; the lock rule covers the group grip and move buttons;
  - **controls:** the injected controls are buttons with the required ARIA attributes, not navigation links;
  - **help text:** the FAQ text mentions moving and collapsing groups.

  The CSP inline-handler test, the style ratchet, the inline-JS lint and the generated-artifact parity test already guard the rest.
- **Regression.** All existing sidebar, layout, skin and markup-pinning tests stay as they are. If the implementation forces a change to one, that is a signal to change the implementation, not the test.
- **Deliberate gaps.**
  - There's no browser end-to-end drag test: the repository has no browser test runner for dashboard interactions. Drag geometry is covered by unit-testing the slot computation, plus a manual check.
  - There's no automated accessibility scanner, because the repository has none. That metric is manual.

**Success metrics → verification.**
- **"New focused tests pass in CI and every existing sidebar and layout test passes unchanged, with none removed or loosened."**
  - Behavioural test: the suites above plus the existing ones, gated by CI.
  - The "none removed or loosened" half is **Manual — captured in the implementation test plan**: a reviewer confirms that the diff touches no existing test assertions.
- **"No bug report in the 30 days after the first v6 release that ships the feature about links in the wrong group, missing links, or presets or exports failing to apply."** **Manual — captured in the implementation test plan** (post-release observation of the issue tracker).
- **"An automated accessibility check of the sidebar reports no new violations, and a keyboard-only and screen-reader walkthrough completes every move, cancel and collapse with no pointer."** **Manual — captured in the implementation test plan.** Both halves are manual; the keyboard and announcement behaviour underneath is also covered by the DOM-level tests above.
- **"No usage metric is set."** Nothing to verify, by design.

**Manual reviews before acceptance.**
- **Visual and UX review of the heading controls and markers** in light and dark themes, on desktop and in the phone drawer, using the repository's dashboard render-evidence screenshots. **Manual — captured in the implementation test plan.**
- **Pointer drag check in Chromium and Firefox:** the drop lands only between groups and never moves a link. **Manual — captured in the implementation test plan.**
- **Screen-reader walkthrough** of pick-up, move, drop, cancel and collapse, checking that announcements and expanded state are spoken. **Manual — captured in the implementation test plan.**

## Milestones & Tasks

### Milestone 1: Viewers can put sidebar groups in their own order

**What changes.**
- **Moving groups.** Every top-level sidebar group gets a grip and Move up / Move down controls on its heading. A viewer can move a whole group (heading and links together) by dragging it, by keyboard (pick up, arrows, drop or Escape, or Alt+↑/↓ for a single step) or by single clicks.
- **What stays put.** Links never change group, and the main dashboard, the links inside each group and agent rows keep their order.
- **Saving.** The new order is remembered in that browser and is part of the saved layout: presets save and restore it, export/import carry it, "Reset layout to default" (with Undo) and "Reset to skin" restore the default order, and the layout status shows "(modified)" after a move.
- **Old and hidden.** Older presets and exports still apply, with the default order. Hidden or feature-disabled groups keep their place and are skipped by moves.
- **Lock and display mode.** The owner's layout lock removes the controls, and display mode never saves.

**Validation point.** CI is green with the new order-core unit tests, the DOM-level order and keyboard tests, the snapshot round-trip harness for order, and the static contract tests. All existing sidebar, layout and skin tests pass unchanged. A viewer can move each group to the first and last visible position and see it kept after a reload.

#### - [ ] Task: Give every sidebar group a stable id
**Id:** 7d23c361-ae09-4110-90fe-41b09f6439e5
**Repo:** hive
**Depends on:** none
**Execution:** agent

Two of the eleven sidebar groups (Resources and Intelligence) have no identity, so their position and collapsed state can't be saved by name. This task gives them stable ids next to the existing ones, without changing any group's heading, links or default order, and regenerates the dashboard page.

*Technical detail:* [context.md#task-give-every-sidebar-group-a-stable-id](./context.md#task-give-every-sidebar-group-a-stable-id)

**Acceptance criteria**:
- [ ] Every top-level sidebar group, including Resources and Intelligence, has a unique, stable id.
- [ ] Group headings, links and the default group order look exactly as before.
- [ ] The generated dashboard page matches its sources.

#### - [ ] Task: Add the nav-groups module with order rules and heading move controls
**Id:** 46e310db-0a0d-4177-8761-de06147ea923
**Repo:** hive
**Depends on:**
- 7d23c361-ae09-4110-90fe-41b09f6439e5 — Give every sidebar group a stable id
**Execution:** agent

This task creates the self-contained script that owns sidebar group arrangement. It contains:
- the pure rules for normalising a saved order and moving a group one visible position;
- storage of the order, which saves nothing in display mode;
- applying an order by moving whole group nodes;
- the grip and Move up / Move down buttons added to each heading at runtime;
- a refresh that hides groups with no visible links and disables the end buttons.

Every move is refused while the owner's layout lock is on.

*Technical detail:* [context.md#task-add-the-nav-groups-module-with-order-rules-and-heading-move-controls](./context.md#task-add-the-nav-groups-module-with-order-rules-and-heading-move-controls)

**Acceptance criteria**:
- [ ] Each sidebar group heading shows a grip and Move up / Move down buttons on hover or focus (always on touch), and none of them is treated as a navigation link.
- [ ] Clicking Move up or Move down moves the whole group one visible position, skipping hidden groups. The button that can't apply at either end is disabled.
- [ ] A saved order with unknown or duplicate groups, or missing a newly added group, is shown as the cleaned order, with the new group next to its default neighbour.
- [ ] A group with no visible links is hidden and keeps its saved position.
- [ ] With the layout lock on, the grip and move buttons are unavailable and no move happens; in display mode no order is saved.

#### - [ ] Task: Add group drag and keyboard reordering
**Id:** 13124450-c0f5-45f3-bfec-7582763f58da
**Repo:** hive
**Depends on:**
- 46e310db-0a0d-4177-8761-de06147ea923 — Add the nav-groups module with order rules and heading move controls
**Execution:** agent

This task adds pointer drag of a whole group by its grip, with drop positions only between groups, and the keyboard model on the grip: Space or Enter to pick up and drop, arrows to move, Escape to cancel, focus leaving the grip to commit, and Alt+↑/↓ for a single step. Each step is announced with the group's name and position, and focus stays on the grip. Group drags and link drags stay separate, so neither can drop into the other's targets.

*Technical detail:* [context.md#task-add-group-drag-and-keyboard-reordering](./context.md#task-add-group-drag-and-keyboard-reordering)

**Acceptance criteria**:
- [ ] Dragging a group and releasing it over another group's links places it directly before or after that group, never inside it. No link changes group.
- [ ] Dragging a link over another group and releasing it leaves the link in its original group.
- [ ] By keyboard alone, a viewer can pick up a group, move it, and drop it or cancel. Cancelling restores the original order exactly, and Alt+↑/↓ moves the focused group one step.
- [ ] Every pick-up, move, drop and cancel is announced with the group's name and position, for example "Usage group, position 3 of 9", and focus stays on the grip.
- [ ] Neither drag nor keyboard reordering works while the layout lock is on.

#### - [ ] Task: Save group order with the dashboard layout
**Id:** 24ef6943-20e5-4f9d-93e9-8a1ecbbfcd2d
**Repo:** hive
**Depends on:**
- 46e310db-0a0d-4177-8761-de06147ea923 — Add the nav-groups module with order rules and heading move controls
**Execution:** agent

This task adds group order to the existing layout snapshot, so every layout feature covers it: presets, export/import, "Reset layout to default" with Undo, "Reset to skin" and the "(modified)" status. It applies the saved order at start-up, updates the reset confirmation wording, extends the layout-lock style to the new controls, and adds the changelog fragment. Older presets and exports apply the default order.

*Technical detail:* [context.md#task-save-group-order-with-the-dashboard-layout](./context.md#task-save-group-order-with-the-dashboard-layout)

**Acceptance criteria**:
- [ ] A group order survives a reload, is saved in a preset and restored when the preset is applied, and is carried by export and import.
- [ ] The layout status shows "(modified)" after a group move and not after the preset is re-applied.
- [ ] "Reset layout to default" shows the default group order and says it resets sidebar group order; Undo restores the previous order.
- [ ] "Reset to skin" shows the default group order.
- [ ] A preset or export saved before this feature applies without error and shows the default group order.
- [ ] Dashboard section order, links within groups and agent rows are unchanged by any group move.

#### - [ ] Task: Test group reordering and its saved layout
**Id:** 51089ad0-25d9-45c3-9223-634087aa0d1f
**Repo:** hive
**Depends on:**
- 13124450-c0f5-45f3-bfec-7582763f58da — Add group drag and keyboard reordering
- 24ef6943-20e5-4f9d-93e9-8a1ecbbfcd2d — Save group order with the dashboard layout
**Execution:** agent

This task adds the focused tests for Milestone 1:
- a Node unit suite over the order rules, heading move controls, drag-slot computation and keyboard model;
- Go static contract checks on group ids, the module's manifest entry, unchanged heading markup, the snapshot wiring and the lock style;
- a Go-driven Node harness that round-trips group order through the real layout functions.

Existing tests are not changed.

*Technical detail:* [context.md#task-test-group-reordering-and-its-saved-layout](./context.md#task-test-group-reordering-and-its-saved-layout)

**Acceptance criteria**:
- [ ] Tests prove that normalisation drops unknown and duplicate groups and places new groups by their default neighbour, and that visible moves skip hidden groups.
- [ ] Tests prove that order round-trips through preset, export/import, reset and Undo, and that old snapshots and the skin baseline equal the default.
- [ ] Tests prove that keyboard pick-up, move, drop and cancel, the announcements, and the lock and display-mode guards behave as specified.
- [ ] Static checks prove that every group has a stable id and that heading markup and default order are unchanged.
- [ ] CI is green, and no existing test was removed or weakened.

### Milestone 2: Viewers can fold away groups they don't need

**What changes.**
- **Collapsing.** Each group heading becomes a collapse/expand control that works by mouse and keyboard and is announced as expanded or collapsed. A collapsed group shows only its heading.
- **Nothing lost.** If the current page is in a collapsed group, the heading is marked active. If a link inside it has something waiting for the viewer (for example the activity monitor's "waiting on you" count or unread Inbox items), the heading shows a waiting marker until the count clears.
- **Saving.** Collapsed groups are remembered with the rest of the layout. Presets, export/import, reset (and Undo) and the "(modified)" status all cover them, and older layouts open with every group expanded.
- **Lock.** Collapsing still works when the owner has locked the layout.

**Validation point.** CI is green with the collapse and marker tests, the snapshot round-trip harness extended to collapsed groups, and the static ARIA contract checks. Collapsing a group, reloading and applying a preset all show the expected expanded and collapsed state.

#### - [ ] Task: Make group headings collapsible with active and waiting markers
**Id:** 10d43a3f-7fd4-45e3-8ace-d7d61c3987ab
**Repo:** hive
**Depends on:**
- 46e310db-0a0d-4177-8761-de06147ea923 — Add the nav-groups module with order rules and heading move controls
**Execution:** agent

This task turns each group's heading text into a real toggle button that collapses the group to its heading and expands it again, and tells screen readers whether it is expanded or collapsed. A collapsed heading shows a marker when the current page is inside it, and a waiting marker when a link inside has a non-zero attention count (the activity monitor's waiting count, or Inbox). Both are kept current as the page changes. Collapse stays available under the layout lock.

*Technical detail:* [context.md#task-make-group-headings-collapsible-with-active-and-waiting-markers](./context.md#task-make-group-headings-collapsible-with-active-and-waiting-markers)

**Acceptance criteria**:
- [ ] Activating a group heading by click, Enter or Space hides its links and leaves the heading visible; activating it again shows them. A screen reader reports expanded or collapsed.
- [ ] Toggling collapse never changes group order or starts a move.
- [ ] When the current page is in a collapsed group, its heading is marked active and the group stays collapsed.
- [ ] A collapsed heading shows a waiting marker while a contained attention count is non-zero, and the marker clears when it reaches zero. Project, knowledge and contributor totals never light it.
- [ ] Collapse still works when the layout lock is on, and is not saved in display mode.

#### - [ ] Task: Save collapsed groups with the dashboard layout
**Id:** 72190ae6-68b4-438e-9102-d1a9017c2cad
**Repo:** hive
**Depends on:**
- 24ef6943-20e5-4f9d-93e9-8a1ecbbfcd2d — Save group order with the dashboard layout
- 10d43a3f-7fd4-45e3-8ace-d7d61c3987ab — Make group headings collapsible with active and waiting markers
**Execution:** agent

This task adds collapsed groups to the layout snapshot next to group order, so presets, export/import, reset with Undo, "Reset to skin" and the "(modified)" status cover them. It also adds the changelog fragment for collapse. Older layouts open with every group expanded, and a hidden group keeps its collapsed state until it reappears.

*Technical detail:* [context.md#task-save-collapsed-groups-with-the-dashboard-layout](./context.md#task-save-collapsed-groups-with-the-dashboard-layout)

**Acceptance criteria**:
- [ ] Collapsed groups survive a reload, are saved in and restored from presets, and are carried by export and import.
- [ ] The layout status shows "(modified)" after a collapse and not after the preset is re-applied.
- [ ] "Reset layout to default" and "Reset to skin" expand every group; Undo restores the previous collapsed groups.
- [ ] A layout saved before this feature opens with every group expanded.
- [ ] A group hidden while collapsed reappears in its saved position, still collapsed.

#### - [ ] Task: Test group collapse, markers and saved collapsed state
**Id:** f61fd78d-96a2-4205-bd06-67419f9a36d2
**Repo:** hive
**Depends on:**
- 51089ad0-25d9-45c3-9223-634087aa0d1f — Test group reordering and its saved layout
- 72190ae6-68b4-438e-9102-d1a9017c2cad — Save collapsed groups with the dashboard layout
**Execution:** agent

This task extends the Milestone 1 test files to cover collapse:
- toggle behaviour and expanded state;
- the active and waiting markers, including clearing at zero and ignoring totals;
- collapse under the lock;
- the collapsed field round-tripping through preset, export/import, reset and Undo, with defaults for old snapshots;
- static checks that the toggle is a real button with expanded state.

*Technical detail:* [context.md#task-test-group-collapse-markers-and-saved-collapsed-state](./context.md#task-test-group-collapse-markers-and-saved-collapsed-state)

**Acceptance criteria**:
- [ ] Tests prove that collapse toggles only the group's own presentation and expanded state, never its order.
- [ ] Tests prove that the active and waiting markers appear and clear as specified, and that totals never light the waiting marker.
- [ ] Tests prove that collapsed groups round-trip through every layout feature, and that old snapshots open fully expanded.
- [ ] CI is green, and no existing test was removed or weakened.

### Milestone 3: The dashboard explains how to arrange sidebar groups

**What changes.**
- **In-page help.** The FAQ answer on reordering, hiding and resetting now covers moving groups (pointer, keyboard with Alt+↑/↓, and click) and collapsing them, and points to the v6 documentation.
- **User docs.** The dashboard layout, glossary and UI-map pages describe group order and collapse, how they're saved with presets, export/import and reset, and how they behave under the owner's layout lock.
- **Skins doc.** The skins format page notes that skins can't set group order.

It's separate from the code milestones so the wording can be reviewed once both behaviours exist, but it ships in the same release.

**Validation point.** CI is green, including the static check that the FAQ mentions moving and collapsing groups and the docs citation guard. A reader can follow the docs to move, collapse, save, export and reset groups.

#### - [ ] Task: Update the in-page layout help for sidebar groups
**Id:** 0e34fe5f-26e3-4d51-9bcb-620b273ad9dc
**Repo:** hive
**Depends on:**
- 24ef6943-20e5-4f9d-93e9-8a1ecbbfcd2d — Save group order with the dashboard layout
- 72190ae6-68b4-438e-9102-d1a9017c2cad — Save collapsed groups with the dashboard layout
**Execution:** agent

This task rewrites the dashboard's FAQ answer on reordering, hiding and resetting. It explains how to move a group by pointer, keyboard (including Alt+↑/↓) and single clicks, how to collapse and expand a group, and that both are saved with layout presets, export/import and reset. It points the docs link at the v6 documentation, adds a static check for the new wording, and adds a changelog fragment.

*Technical detail:* [context.md#task-update-the-in-page-layout-help-for-sidebar-groups](./context.md#task-update-the-in-page-layout-help-for-sidebar-groups)

**Acceptance criteria**:
- [ ] The FAQ answer explains moving a group by pointer, by keyboard with the single-step shortcut, and by single clicks, plus collapsing and expanding a group.
- [ ] The FAQ links to the v6 dashboard documentation.
- [ ] The generated dashboard page matches its sources, and CI is green.

#### - [ ] Task: Document sidebar group order and collapse
**Id:** 2ce85347-b1c3-4e21-9a64-abe1b2302b79
**Repo:** hive
**Depends on:**
- 24ef6943-20e5-4f9d-93e9-8a1ecbbfcd2d — Save group order with the dashboard layout
- 72190ae6-68b4-438e-9102-d1a9017c2cad — Save collapsed groups with the dashboard layout
**Execution:** agent

This task updates the user documentation for the new behaviour:
- the dashboard layout page gains a section on moving and collapsing sidebar groups and how they're saved, exported, imported and reset;
- the glossary's statement that reordering only affects the Dashboard group is corrected;
- the UI map mentions moving and collapsing groups;
- the skins format page notes that skins can't set group order and that the owner's layout lock disables group moves.

*Technical detail:* [context.md#task-document-sidebar-group-order-and-collapse](./context.md#task-document-sidebar-group-order-and-collapse)

**Acceptance criteria**:
- [ ] The dashboard layout documentation explains moving groups by pointer, keyboard (including the single-step shortcut) and click, and collapsing and expanding groups.
- [ ] The docs state that group order and collapse are saved with presets, export/import and reset, and that "Reset to skin" restores the default arrangement.
- [ ] The glossary no longer says reordering only affects the Dashboard group, and the skins format page says skins can't set group order.
- [ ] The docs citation guard passes.

## Open Questions

- **Does HTML5 group drag stay reliable while the sidebar is being redrawn?**
  - **What it depends on:** the sidebar sorts its Dashboard links and redraws the agent tree on every status frame. A group drag can be in progress while those run, and whether that ever cancels or drops the drag in Chromium or Firefox only shows up by exercising it in a real browser. Order application already skips moves while nothing has changed, and the refresh never moves nodes.
  - **What the implementer does:** during the manual pointer-drag check, if a group drag is interrupted by a status frame, stop applying the per-frame sidebar sort while a group drag is in progress (a small guard in the same task). If the drag still can't be made reliable, STOP and ask the user before cutting or weakening pointer drag; the spec requires it, and keyboard and click moves alone aren't an accepted substitute.

No other questions are open. Everything else was settled during discovery (see the assumption log), or follows from the spec's recorded decisions.

## Out of Scope

- **Moving links between groups**, or creating, renaming, merging or deleting sidebar groups (spec non-goal).
- **Hiding a whole group from the sidebar.** Viewers can collapse a group, and still hide individual section links as today (spec non-goal). Groups that end up with no visible links for system reasons are hidden automatically; that is not a viewer-facing hide control.
- **Letting a skin set default group order or default collapsed groups.** Skins only gain the layout lock over group moves; the skin format and skin compiler are unchanged (spec non-goal).
- **Syncing a viewer's group arrangement across browsers or devices, or storing it on the server.** It stays browser-local with the rest of the layout (spec non-goal).
- **Changing the default group order, group names, or which links belong to which group** (spec non-goal).
- **Changing how the "All agents" tree inside the Agents group expands and collapses** (spec non-goal). Its own toggle and storage key are untouched and independent of the Agents group's new collapse.
- **Blocking preset apply, import or reset while the owner's layout lock is on.** The lock disables interactive group moves only, matching how it already treats section order (assumption log: "Layout lock covers interactive reordering only").
- **A browser end-to-end test runner or an automated accessibility scanner for the dashboard.** None exists in the repository; drag geometry and accessibility are covered by unit tests plus manual checks in the implementation test plan.
- **Correcting unrelated stale docs found during research.** These are the older group table in the dashboard design-system doc, the skins-layers note that saving a skin snapshots viewer tweaks (not implemented on v6), and the unimplemented `chrome.nav` skin field. None is touched by this plan.
- **Backporting to v5.** Implementation targets `v6` only (spec constraint).
