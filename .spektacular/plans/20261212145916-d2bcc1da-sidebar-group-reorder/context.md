---
created_date: "2026-12-13"
document_status: final
closed_date: "2026-12-13"
---

# Context: 20261212145916-d2bcc1da-sidebar-group-reorder

## Current State Analysis

All references are `origin/v6` at `a7e30b42f`.
- **Generated page.** `src/pkg/dashboard/static/index.html` is generated from `src/pkg/dashboard/static-src/**` in `manifest.txt` order (`webstatic/indexgen.go:12-19`). Edit the sources, then run `make dashboard-gen` and commit both.
- **Sidebar groups.** `static-src/html/sidebar.html:11-113` defines 11 `.oc-nav-group`s in a fixed order. Resources (:65) and Intelligence (:70) have no id. `#system-gauges` (:116) and the footer follow the groups inside `#oc-sidebar`.
- **What can be reordered today:**
  - Dashboard-group links, via `data-nav-order-grip="dashboard"` (`layout.js:133`, listeners in `initDashboardSidebarLayoutControls` at `layout.js:147`, scoped to that group). Their order is the main dashboard's section order.
  - Agent rows, via `data-nav-order-grip="agent"` (`sidebar.js` ~:415-470, scoped to `#oc-agent-tree`).
  - Groups have no order or collapse of their own. The only collapses are the "All agents" tree (`ocToggleAgentTree`, key `hive-agent-tree-collapsed`) and user-made agent groups (`hive-sidebar-collapsed`).
- **Layout snapshot.** `layout.js:77-116` covers snapshot, normalise (a whitelist), equals, default, presets, applied marker, menu state, write (display-mode guarded), apply, lock, reset to skin, export/import and reset with Undo.
- **Skin baseline.** `skins.js:117-178` builds a baseline without nav fields. `lock_layout` arrives through `/api/skins`, and `skins.js:219` passes it to `dashboardSetLayoutLocked`. Lock enforcement is the CSS at `css/skin-layout.css:59-63` plus the guard in `dashboardStartDrag`.
- **Visibility sources:**
  - `dashboardSortSidebar` (`layout.js:136`) sets `group.hidden` when a group has zero items.
  - `applyACMMVisibility` (`config-dialog.js:551-585`) uses inline `style.display` on every SSE frame.
  - Experience layers (`experience.js:121-152`) add `xp-nav-hidden`.
  - `hfRenderPinned` (`pinned-filters.js:4`) handles Filters.
  - Sessions, customers and search set `nav.hidden`.

  Groups emptied only by layers still show their headings today.
- **Active link and badges.** `ocNavigate` (`agent-detail.js:239`) sets `.active`. Attention badges use `data-zero` for zero and `[hidden]` while loading; `.oc-nav-count--waiting` is the attention pill.
- **Server.** No server code reads the viewer snapshot. `skin.LayoutSnapshot` (`skin/layout.go:25-43`) is output-only.

## Per-Task Technical Notes

All line numbers are `origin/v6` at `a7e30b42f`. Branch from current `v6`; if anchors have moved, re-locate them by the function or markup named. Every task that edits `src/pkg/dashboard/static-src/**` must also regenerate `src/pkg/dashboard/static/index.html` with `make dashboard-gen` (equivalently `go generate ./pkg/dashboard/webstatic/` from `src/`) and commit both files; never hand-edit `static/index.html`. Never run the dashboard test suites locally (repo knowledge: `ci-is-the-verdict`, `agent-pane-test-suite-hazard`); `gofmt -l` on changed `.go` files is the only local check. Requirement attribution: every requirement in the spec is carried out in repo `hive`, in the files listed per task below.

### Task: Give every sidebar group a stable id

- `src/pkg/dashboard/static-src/html/sidebar.html:65` — change `<div class="oc-nav-group">` (Resources) to `<div class="oc-nav-group" id="resources-nav-group">`. Keep `id` immediately after `class` (the test parser `sidebarGroupStartRE` in `sidebar_groups_layout_test.go:24` captures the first `id="…"`; no `data-*-id` may precede it).
- `src/pkg/dashboard/static-src/html/sidebar.html:70` — same for Intelligence: `id="intelligence-nav-group"`.
- Do not touch the `<div class="oc-nav-label">…</div>` lines (pinned byte-for-byte by `sidebar_groups_layout_test.go:25`, `discord_help_link_test.go:15`, `dashboard_agents_l6_default_test.go:122`, `review_queue_view_9607_test.go:16-17`) or the group order (`sidebar_groups_layout_test.go:101`).
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: stable identity for "Every group can be reordered", "Arrangement is remembered per viewer".
- **Complexity**: Low
- **Token estimate**: ~8k tokens
- **Agent strategy**: Single agent, sequential execution.

### Task: Add the nav-groups module with order rules and heading move controls

- `src/pkg/dashboard/static-src/js/nav-groups.js` (new) — multi-line function style (so node tests and `jsFunc` can extract), header comment stating scope and invariants. Contents:
  - Pure core: `navGroupsNormalizeOrder(saved, defaultOrder)` modelled on `dashboardLayoutNormalize` in `static-src/js/layout.js` (whitelist known ids, drop duplicates, place missing id after nearest preceding default neighbour else before next; non-array/empty → `defaultOrder.slice()`); `navGroupsNormalizeCollapsed(saved, defaultOrder)` (non-object → `{}`, keep known ids with truthy values as `true`) — implemented here so Milestone 2 only wires it; `navGroupsMoveVisible(order, id, delta, visibleIds)` (swap with the next visible id in direction `delta`, hidden ids keep their absolute slots relative to visible neighbours; unchanged at ends or if `id` not visible); `navGroupsVisiblePosition(order, id, visibleIds)` → `{index (1-based), total}`.
  - Constants: `NAV_GROUP_ORDER_KEY='hive.dashboard.navGroupOrder'`, `NAV_GROUPS_COLLAPSED_KEY='hive.dashboard.navGroupsCollapsed'`, `NAV_GROUP_SELECTOR='#oc-sidebar > .oc-nav-group[id]'`, `NAV_GROUP_ANCHOR_ID='system-gauges'`, `NAV_GROUP_ALWAYS_VISIBLE=['oc-agent-nav-group']`.
  - Default order: `navGroupsDefaultOrder()` captures ids of `NAV_GROUP_SELECTOR` in DOM order on first call (must run before any saved order is applied — call it at the top of the start-up hook) and caches them.
  - Storage: `navGroupsCurrentOrder()` / `navGroupsCurrentCollapsed()` read + normalise localStorage (try/catch like `dashboardHiddenSectionsRead`); `navGroupsWrite(order, collapsed)` returns early when `window.hiveDisplayMode && window.hiveDisplayMode()` (same guard as `dashboardLayoutWrite`, `layout.js:94`), writes each key, then calls `dashboardUpdateLayoutMenuState()` if defined.
  - `navGroupsIsLocked()` → `document.body.classList.contains('dashboard-layout-locked')` (class toggled by `dashboardSetLayoutLocked`, `layout.js:99`).
  - `navGroupsApply(order, collapsed)` — compute current DOM order; only if different, `sidebar.insertBefore(groupEl, anchor)` for each id in order where `anchor=document.getElementById(NAV_GROUP_ANCHOR_ID)` (falls back to appending after the last group, never `appendChild(nav)` past the footer; `#oc-sidebar` children per `sidebar.html:1-130`: logo, groups, `#system-gauges` at :116, footer). Collapsed handling is a no-op until Milestone 2 wires the class (keep the parameter).
  - `navGroupsEnsureControls()` — idempotent; for each group, inside its existing `.oc-nav-label`, prepend `<button type="button" class="oc-nav-group-grip" draggable="true" data-nav-group-grip data-group="<id>" aria-pressed="false" aria-label="Move <Label> group" title="Drag, or focus and press Space then ↑/↓; Alt+↑/↓ moves one step">⠿</button>` and append Move up / Move down buttons `class="oc-nav-group-move" data-action="moveNavGroupUp|moveNavGroupDown" data-arg-types="t" data-stop="1" aria-label="Move <Label> group up|down"` (dispatcher: `static-src/js/tooltips-dialogs.js:171-260`; no `on*=` attributes — `csp_inline_handlers_test.go:84`; no `style=` — `webstatic/style_ratchet_test.go:81`). Label text read from the label's text node before injection; never use `.oc-nav-item` for controls (drawer close rule and link-parsing tests).
  - `navGroupsVisibleIds()` — one visibility definition: a group is visible iff not `[hidden]`, computed `display !== 'none'`, and (id in `NAV_GROUP_ALWAYS_VISIBLE` or has ≥1 `.oc-nav-item` whose computed display is not `none`; muted `.oc-nav-item-hidden` rows count as visible).
  - `navGroupsRefresh()` — idempotent (write attributes/classes only when they differ): toggle `oc-nav-group--empty` on groups that are not visible only because they have no visible link; set `disabled` on the first visible group's Move up and last visible group's Move down. Called at the end of `dashboardSortSidebar` (wired in the snapshot task) and by the observer added in Milestone 2.
  - Actions: `moveNavGroupUp(el)` / `moveNavGroupDown(el)` → if locked return; id from `el.closest('.oc-nav-group').id`; `next=navGroupsMoveVisible(...)`; `navGroupsApply(next)`; `navGroupsWrite(next, navGroupsCurrentCollapsed())`; announce via `dashboardLayoutAnnounce` (`layout.js`, writes `#dashboard-layout-live`, `html/topbar.html:149`) as "<Label> group, position i of n"; keep focus on the clicked button (re-focus after the DOM move); `navGroupsRefresh()`.
  - Start-up hook `initNavGroups()` on `DOMContentLoaded`: `navGroupsDefaultOrder()`, `navGroupsEnsureControls()`, `navGroupsApply(navGroupsCurrentOrder(), navGroupsCurrentCollapsed())`, `navGroupsRefresh()`. Register it after `initDashboardSectionLayout` (`layout.js:148`) by manifest position.
- `src/pkg/dashboard/static-src/manifest.txt:98` — add `js/nav-groups.js` on the line after `js/layout.js` (`webstatic/indexgen_test.go:42` requires every file listed and used).
- `src/pkg/dashboard/static-src/css/sidebar.css:37-77` — add new rules (separate rules; do not edit the selector lists at :67, :70, :77 pinned by `sidebar_nav_indent_19282_test.go:41-56`): `.oc-nav-group-grip, .oc-nav-group-move` sized from `var(--oc-nav-grip-w)`, hidden (`opacity:0`) until `.oc-nav-label:hover` / `:focus-within`, always visible under `@media (hover: none), (pointer: coarse)` (reuse the existing query, no new raw breakpoint — `TestStyleRatchetRawBreakpoints`); `.oc-nav-group--empty { display:none; }`; `[disabled]` styling. Tokens only (`style_ratchet_test.go:33-39`).
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: "Every group can be reordered", "Groups move whole, links stay put", "Group moves change only the sidebar", "Single-click move controls", "Moves are announced and keep focus" (buttons), "Older and unknown saved data", "Hidden groups keep their place", "Owner layout lock", "Display mode does not save".
- **Complexity**: High
- **Token estimate**: ~45k tokens
- **Agent strategy**: Parallel analysis, sequential integration — one agent writes the pure core + storage, a second the DOM/controls/CSS against the agreed interface in the plan's Data Structures section; integrate and regenerate sequentially.

### Task: Add group drag and keyboard reordering

- `src/pkg/dashboard/static-src/js/nav-groups.js` — add `initNavGroupInteraction()` called from `initNavGroups()`:
  - Pointer drag: module-level `navGroupDrag=null`. `dragstart` on `[data-nav-group-grip]` (delegated from `#oc-sidebar`): if locked, `preventDefault()` and return; set `navGroupDrag={id, startOrder}`; `dataTransfer.effectAllowed='move'`, `setData('text/plain', id)`; grip `aria-pressed=true`; announce "Moving <Label> group." `dragover` on `#oc-sidebar`: return unless `navGroupDrag` (inner link/agent drags keep their own state and ignore foreign drags — `layout.js:147` `if(!dragged)return`, `sidebar.js:519-520` `if (!_sidebarDragAgent && !_sidebarDragGroup) return;`); `preventDefault()`; compute slot with a pure helper `navGroupsDropSlot(visibleRects, y)` → index among visible groups (before a group when `y` < its midpoint); show a single `.oc-nav-group-drop-indicator` element inserted between groups. `drop`: compute new order (move id to slot among visible ids, hidden ids keep slots), apply, write, announce "<Label> group moved, position i of n", refresh. `dragend`/`dragleave` outside sidebar: remove indicator, reset state, `aria-pressed=false`.
  - Keyboard on `[data-nav-group-grip]` (`keydown`, delegated): if locked return. `Alt+ArrowUp/Down` → single visible step + write + announce (matches existing grip shortcut; title text `Alt+↑/↓`). `Space`/`Enter` when not picked up → `aria-pressed=true`, remember `startOrder`, announce "Picked up <Label> group, position i of n. Use arrow keys to move, Space or Enter to drop, Escape to cancel." `ArrowUp/Down` while picked up → `navGroupsMoveVisible`, `navGroupsApply` (no write), re-focus grip, announce position. `Space`/`Enter` while picked up → write, `aria-pressed=false`, announce "Dropped <Label> group, position i of n". `Escape` → `navGroupsApply(startOrder)`, re-focus, announce "Move cancelled." `focusout` while picked up → treat as drop (assumption log). `preventDefault()` on handled keys so the page doesn't scroll. Pattern reference: section-card keyboard handler in `initDashboardSectionLayout` (`layout.js:146`), `dashboardRestoreSnapshot`.
- `src/pkg/dashboard/static-src/css/sidebar.css` — `.oc-nav-group-drop-indicator` (token-based height/colour, like `.oc-drop-indicator`), `.oc-nav-group-grip[aria-pressed="true"]` visible state.
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: "Pointer drag between groups only", "Keyboard reordering", "Moves are announced and keep focus", "Existing link reordering keeps working", "Owner layout lock".
- **Complexity**: Medium
- **Token estimate**: ~30k tokens
- **Agent strategy**: Single agent, sequential execution (one file, tightly coupled handlers).

### Task: Save group order with the dashboard layout

- `src/pkg/dashboard/static-src/js/layout.js:77` `dashboardLayoutSnapshot` — add `navGroupOrder:(typeof navGroupsCurrentOrder==='function'?navGroupsCurrentOrder():[])` to the returned object. Keep the existing `hidden:hidden` substring (`dashboard_section_cards_test.go:579-598`).
- `src/pkg/dashboard/static-src/js/layout.js:84` `dashboardNormalizeSnapshot` — add `navGroupOrder: typeof navGroupsNormalizeOrder==='function' ? navGroupsNormalizeOrder(src.navGroupOrder, navGroupsDefaultOrder()) : []` (and, in this task, also pass through `navGroupsCollapsed` as `{}` placeholder only if Milestone 2 lands in the same PR; otherwise leave it to the collapse task). Keep `src.hidden` substring.
- `src/pkg/dashboard/static-src/js/layout.js:85` `dashboardSnapshotEquals` — add `if(JSON.stringify(a.navGroupOrder)!==JSON.stringify(b.navGroupOrder))return false;`.
- `src/pkg/dashboard/static-src/js/layout.js:87` `dashboardLayoutDefaultSnapshot` — inherits defaults through normalise (absent → default order); no change needed beyond verifying.
- `src/pkg/dashboard/static-src/js/layout.js:95` `dashboardApplySnapshotState` — after existing writes: `if(typeof navGroupsApply==='function'){navGroupsApply(state.navGroupOrder,null);navGroupsWrite(state.navGroupOrder,navGroupsCurrentCollapsed());}`; keep the existing `ocUpdateSidebarAgents()` call (pinned at `dashboard_section_cards_test.go:536`).
- `src/pkg/dashboard/static-src/js/layout.js:116` `resetDashboardLayout` — add `localStorage.removeItem('hive.dashboard.navGroupOrder')` (use the module constant behind `typeof`) next to `localStorage.removeItem(DASHBOARD_LAYOUT_KEY)` (substring pinned at `dashboard_section_cards_test.go:648`); after DOM reset call `navGroupsApply(navGroupsDefaultOrder(),{})` behind `typeof`; update the confirm message to "…section order, collapsed sections, hidden sections, sidebar group order and collapsed groups, and saved layout display tweaks…". Undo already applies `before` via `dashboardApplySnapshotState`.
- `src/pkg/dashboard/static-src/js/layout.js:136` `dashboardSortSidebar` — append `if(typeof navGroupsRefresh==='function')navGroupsRefresh();` at the end (runs every status frame; refresh is idempotent and never moves nodes).
- `src/pkg/dashboard/static-src/js/skins.js:117-178` — no change (skin `snap` has no nav fields → normalises to default; "Reset to skin" at `layout.js:103` therefore restores the default order).
- `src/pkg/dashboard/static-src/css/skin-layout.css:59-63` — add a separate rule `body.dashboard-layout-locked .oc-nav-group-grip, body.dashboard-layout-locked .oc-nav-group-move { display: none !important; }` beside the existing one (do not reflow the existing selector list).
- `changelog.d/added-sidebar-group-reorder.md` (new, repository root, not `src/changelog.d/`) — single bullet, e.g. `- Dashboard sidebar groups (Dashboard, Collaborate, Agents, Resources, …) can be put in any order per browser by dragging a group's grip, by keyboard (Space, arrows, Alt+↑/↓) or with Move up / Move down; the order is saved with layout presets, export/import and reset, and the owner's layout lock disables it.`
- `src/pkg/dashboard/static/index.html` — regenerate.
- Guard: the existing Go+node harness `dashboard_section_reorder_9062_test.go:238-317` extracts a fixed function list (`:244`) and stubs a DOM whose `querySelectorAll` returns `[]` for unknown selectors; all new calls from layout.js must be `typeof`-guarded so the harness neither throws `ReferenceError` nor changes its asserted statuses (`'Layout: custom (unsaved)'` → `'Layout: default'`).
- Requirements served: "Arrangement is remembered per viewer", "Arrangement is part of the saved layout", "Reset restores the default arrangement", "Older and unknown saved data is handled safely", "Owner layout lock" (style), "Group moves change only the sidebar".
- **Complexity**: Medium
- **Token estimate**: ~25k tokens
- **Agent strategy**: Single agent, sequential execution (dense one-line functions in one file; edit carefully preserving pinned substrings).

### Task: Test group reordering and its saved layout

- `src/pkg/dashboard/nav_groups.test.js` (new) — `node:test` + `node:assert/strict`; load `static-src/js/nav-groups.js` whole with `vm.runInContext` into a context with fake `document`, `window`, `localStorage` (`getItem/setItem/removeItem/key/length`), `getComputedStyle`, `requestAnimationFrame`, stub `dashboardLayoutAnnounce` recorder (model: `skin_layout_apply.test.js:14-46`). Cases: normalise (unknown, duplicate, missing-with-neighbour, garbage, empty); `navGroupsMoveVisible` skipping hidden and no-op at ends; `navGroupsVisiblePosition`; `navGroupsDropSlot`; `navGroupsApply` moves whole nodes before `#system-gauges`, leaves each group's children identical, no-op when equal; Move up/down actions disabled at visible ends; keyboard pick-up/move/drop/Escape/blur/Alt+arrow with announcement texts; lock → every move path no-op; display mode → no `setItem`.
- `src/pkg/dashboard/sidebar_nav_groups_test.go` (new, `package dashboard`, ≤800 lines — Go file-size ratchet) — static checks via `indexHTML(t)` (`clickable_avatars_test.go:12`), `parseSidebarGroups` (`sidebar_groups_layout_test.go:50`), `jsFunc` (`acmm_per_repo_ui_test.go:30`): every `.oc-nav-group` inside `#oc-sidebar` has a unique `id`; group label set/order unchanged; `js/nav-groups.js` follows `js/layout.js` in `static-src/manifest.txt`; `dashboardLayoutSnapshot`, `dashboardNormalizeSnapshot`, `dashboardSnapshotEquals`, `resetDashboardLayout` reference `navGroupOrder`/the order key; lock CSS covers `.oc-nav-group-grip` and `.oc-nav-group-move`; injected control templates are `<button type="button"` with `aria-label` and are not `oc-nav-item`.
- `src/pkg/dashboard/sidebar_nav_groups_snapshot_test.go` (new, ≤800 lines) — Go-driven node harness copying the pattern of `dashboard_section_reorder_9062_test.go:238-317` (preamble `dashboardLayoutPreamble9062()`, fake `El`/`localStorage`/`document` extended with `getElementById` for group ids and `#system-gauges`, `jsFunc` extraction of the layout functions plus the nav-groups functions, `exec.LookPath("node")` with `t.Skip` message). Cases: order round-trips snapshot→normalise→apply; preset save/apply; export string → import; modified status after move and cleared on re-apply; reset → default order and Undo restores; skin baseline snapshot without nav fields equals untouched default; pre-feature snapshot (no field) applies default without error.
- Existing tests: unchanged (`sidebar_groups_layout_test.go`, `dashboard_section_reorder_9062_test.go`, `dashboard_section_cards_test.go`, `sidebar_nav_indent_19282_test.go`, `skin_layout_apply.test.js`).
- Requirements/AC served: AC "Any group to any position", "Group contents unchanged by a move", "Main page and agents unaffected", "Link reordering unchanged", "Group drop lands between groups", "Keyboard pick up, move, drop, cancel", "Click-only moves", "Announcements and focus", "Persists per browser only", "Presets carry the arrangement", "Export and import carry the arrangement", "Reset and undo" (order), "Old and malformed layouts", "New group slots by default neighbour", "Hidden group keeps its place" (order), "Layout lock", "Display mode".
- **Complexity**: Medium
- **Token estimate**: ~40k tokens
- **Agent strategy**: Medium — 2-3 parallel agents for independent changes (node suite, Go static test, Go+node harness).

### Task: Make group headings collapsible with active and waiting markers

- `src/pkg/dashboard/static-src/js/nav-groups.js` — extend `navGroupsEnsureControls()`: move the label's text node into `<button type="button" class="oc-nav-group-toggle" data-action="toggleNavGroupCollapsed" data-arg-types="t" data-stop="1" aria-expanded="true"><span class="oc-nav-group-chevron" aria-hidden="true">▾</span><span class="oc-nav-group-name">Label</span><span class="oc-nav-group-marker" aria-hidden="true"></span><span class="oc-nav-group-sr"></span></button>` placed between the grip and the move buttons (the static label markup in `sidebar.html` is untouched; injection is runtime only). `toggleNavGroupCollapsed(el)` — not lock-guarded; flips the group's collapsed flag, `navGroupsApply(currentOrder, collapsed)`, `navGroupsWrite(...)` (display-mode guarded), announce "<Label> group collapsed|expanded". `navGroupsApply` now toggles `oc-nav-group--collapsed` and the toggle's `aria-expanded`.
- `src/pkg/dashboard/static-src/js/nav-groups.js` `navGroupsRefresh()` — for collapsed groups: `oc-nav-group--active-inside` when the group contains `.oc-nav-item.active`; `oc-nav-group--attention` when it contains a visible attention badge: `.oc-nav-count--waiting:not([data-zero]):not([hidden])` or `[data-nav-attention]:not([data-zero]):not([hidden])` (zero/non-zero convention: `navCountBind` removes/sets `data-zero`; `setSidebarCountBadge` also sets `hidden=false`); update `.oc-nav-group-sr` text to ", contains the current page" / ", items waiting". Totals (`#repos-sidebar-badge`, `#knowledge-sidebar-badge`, contributors) never qualify.
- `src/pkg/dashboard/static-src/js/nav-groups.js` — add `MutationObserver` on `#oc-sidebar` (`subtree:true, attributes:true, attributeFilter:['class','hidden','style','data-zero']`), coalescing to one `requestAnimationFrame` calling `navGroupsRefresh()`; guard `typeof MutationObserver` (precedent: `static-src/js/config-features.js:122-128`). Refresh writes only on difference so the observer cannot loop.
- `src/pkg/dashboard/static-src/html/sidebar.html:21` — add `data-nav-attention` to the Inbox badge `<span id="inbox-sidebar-badge" class="badge-count oc-nav-count" …>` (after `class`; no test pins this span — verified by grep).
- `src/pkg/dashboard/static-src/css/sidebar.css` — `.oc-nav-group--collapsed > :not(.oc-nav-label) { display:none; }` (class, never `hidden`/inline display — `dashboardSortSidebar` and `hfRenderPinned` own `hidden`, `applyACMMVisibility` in `static-src/js/config-dialog.js:551-585` rewrites inline display each SSE frame); `.oc-nav-group-toggle` reset to look like the existing label (inherit font/colour/uppercase, full-width flex, focus-visible ring via tokens); chevron rotation for collapsed; `.oc-nav-group--active-inside .oc-nav-group-toggle` and `.oc-nav-group--attention .oc-nav-group-marker` styles with existing attention token (as `.oc-nav-count--waiting`). `.oc-nav-group-sr` visually-hidden rule copied from the per-module pattern (`static-src/css/sections-collapse.css:27` `.dashboard-layout-live`: `position:absolute; width:1px; height:1px; overflow:hidden; clip-path:inset(50%); white-space:nowrap`) — there is no shared utility class on v6. Tokens only; separate rules.
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: "Groups can be collapsed and expanded", "Collapse is accessible and separate from moving", "Collapsed groups do not hide where you are or what waits for you", "Owner layout lock" (collapse allowed), "Display mode does not save".
- **Complexity**: Medium
- **Token estimate**: ~30k tokens
- **Agent strategy**: Single agent, sequential execution.

### Task: Save collapsed groups with the dashboard layout

- `src/pkg/dashboard/static-src/js/layout.js:77` `dashboardLayoutSnapshot` — add `navGroupsCollapsed:(typeof navGroupsCurrentCollapsed==='function'?navGroupsCurrentCollapsed():{})`.
- `src/pkg/dashboard/static-src/js/layout.js:84` `dashboardNormalizeSnapshot` — add `navGroupsCollapsed: typeof navGroupsNormalizeCollapsed==='function' ? navGroupsNormalizeCollapsed(src.navGroupsCollapsed, navGroupsDefaultOrder()) : {}`.
- `src/pkg/dashboard/static-src/js/layout.js:85` `dashboardSnapshotEquals` — compare `JSON.stringify(Object.keys(a.navGroupsCollapsed).sort())` with b's.
- `src/pkg/dashboard/static-src/js/layout.js:95` `dashboardApplySnapshotState` — pass `state.navGroupsCollapsed` to `navGroupsApply`/`navGroupsWrite` (replacing the `null`/current placeholder from the order task).
- `src/pkg/dashboard/static-src/js/layout.js:116` `resetDashboardLayout` — also remove `hive.dashboard.navGroupsCollapsed`; reset applies `{}`.
- Hidden-while-collapsed: `navGroupsNormalizeCollapsed` keeps ids of hidden groups (they are known ids), so state survives visibility changes.
- `changelog.d/added-sidebar-group-collapse.md` (new, repository root) — single bullet, e.g. `- Dashboard sidebar groups can be collapsed to their heading; a collapsed heading still marks the current page and anything waiting for you, and collapsed groups are saved with layout presets, export/import and reset.`
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: "Arrangement is part of the saved layout", "Reset restores the default arrangement", "Older and unknown saved data", "Hidden groups keep their place" (collapsed state).
- **Complexity**: Low
- **Token estimate**: ~15k tokens
- **Agent strategy**: Single agent, sequential execution.

### Task: Test group collapse, markers and saved collapsed state

- `src/pkg/dashboard/nav_groups.test.js` — add cases: toggle flips class + `aria-expanded`, never changes order; works when locked; no write in display mode; active marker appears when an `.oc-nav-item.active` is inside a collapsed group and clears when it moves out; waiting marker for `.oc-nav-count--waiting` / `[data-nav-attention]` non-zero, cleared on `data-zero`, ignored for `[hidden]` and for totals; observer-triggered refresh is idempotent (second refresh performs no writes).
- `src/pkg/dashboard/sidebar_nav_groups_snapshot_test.go` — add cases: collapsed map round-trips through snapshot/preset/export-import; modified after collapse; reset expands all and Undo restores; pre-feature snapshot opens fully expanded; collapsed id of a hidden group is retained.
- `src/pkg/dashboard/sidebar_nav_groups_test.go` — add static checks: toggle template is `<button type="button"` with `aria-expanded`; `sidebar.html` Inbox badge carries `data-nav-attention`; collapse CSS uses the class selector and not `[hidden]`.
- Requirements/AC served: AC "Collapse and expand", "Collapse control is accessible and isolated", "Active page and waiting items on collapsed groups", "Presets carry the arrangement" / "Export and import" / "Reset and undo" (collapse half), "Old and malformed layouts" (expanded), "Hidden group keeps its place" (still collapsed), "Layout lock" (collapse allowed).
- **Complexity**: Medium
- **Token estimate**: ~25k tokens
- **Agent strategy**: Medium — 2 parallel agents (node suite; Go harness + static checks).

### Task: Update the in-page layout help for sidebar groups

- `src/pkg/dashboard/static-src/html/faq.html:55-57` — rewrite the answer to "Why can't I see a section, and how do I reorder or hide sections?" (or retitle to include groups) adding: move a whole sidebar group by dragging the `⠿` grip on its heading, by focusing the grip and pressing Space then ↑/↓ then Space/Enter (Escape cancels), by Alt+↑/↓ for one step, or with the Move up / Move down buttons; collapse/expand by activating the group heading; both saved with the avatar menu's **Layout** presets, export/import and **Reset layout to default**; the owner's layout lock disables moving but not collapsing. Replace the `blob/v5/src/docs/dashboard.md#reorder-sections` link with the v6 docs anchor added by the docs task (`blob/v6/src/docs/dashboard.md#…`). No inline styles/handlers.
- `src/pkg/dashboard/sidebar_nav_groups_test.go` — add a static assertion that the FAQ text mentions moving and collapsing sidebar groups and `Alt+↑/↓`.
- `changelog.d/changed-sidebar-group-layout-help.md` (new, repository root) — single bullet describing the updated in-page help.
- `src/pkg/dashboard/static/index.html` — regenerate.
- Requirements served: "Help and documentation describe groups" (in-page half).
- **Complexity**: Low
- **Token estimate**: ~10k tokens
- **Agent strategy**: Single agent, sequential execution.

### Task: Document sidebar group order and collapse

- `src/docs/dashboard.md:199-207` — after "## Reorder sections", add "## Reorder and collapse sidebar groups": pointer drag by heading grip (drop only between groups), keyboard (Space, ↑/↓, Space/Enter, Escape; Alt+↑/↓ single step), Move up / Move down buttons, collapse by heading with active/waiting markers, storage keys `hive.dashboard.navGroupOrder` / `hive.dashboard.navGroupsCollapsed`, saved with presets/export/import, Reset layout to default (with Undo) and Reset to skin restore the default arrangement, hidden groups keep their place, owner layout lock disables moving (not collapsing), display mode does not save. No file:line citations into `static/index.html` (citation guard `src/scripts/check-docs-citations.py:169` scans all `src/docs/*.md`).
- `src/docs/dashboard-glossary.md:75` — correct "reordering … only reorders the Dashboard group" to explain that links never change group and that whole groups can be moved and collapsed.
- `src/docs/dashboard-ui-map.md:66` — add moving/collapsing sidebar groups to the "Choose which sections show and in what order" row.
- `src/docs/skins-format.md:106-121` — add a note below the layout table: skins cannot set sidebar group order or collapsed groups; `lock_layout` also disables viewer group moves.
- `src/docs/skins-layers.md:186` — extend the `lock_layout` comment/explanation to mention group moves.
- Changelog: none (`src/docs/` exempt per `changelog-fragment-exemptions`).
- Requirements served: "Help and documentation describe groups" (user docs half).
- **Complexity**: Low
- **Token estimate**: ~12k tokens
- **Agent strategy**: Single agent, sequential execution.

## Testing Strategy

Per-task test ownership (all run in CI only; never locally):

- **Give every sidebar group a stable id** — covered by `sidebar_nav_groups_test.go` (unique ids, unchanged labels/order) added in the Milestone 1 test task; existing `sidebar_groups_layout_test.go` must pass unchanged.
- **Add the nav-groups module with order rules and heading move controls** — `nav_groups.test.js`: normalise, visible moves, positions, apply-moves-whole-nodes, end-button disabling, hidden-empty, lock no-op, display-mode no-write.
- **Add group drag and keyboard reordering** — `nav_groups.test.js`: drop-slot computation, link drag cannot target groups (state isolation), keyboard pick-up/move/drop/Escape/blur/Alt+arrow and announcement texts, lock no-op. Real-browser drag feel is a manual check.
- **Save group order with the dashboard layout** — `sidebar_nav_groups_snapshot_test.go` (Go-driven node harness on real layout functions): round trip, presets, export/import, modified status, reset + Undo, skin baseline equals default, pre-feature snapshot; `sidebar_nav_groups_test.go`: layout functions reference the field/key, lock CSS covers new controls; existing `dashboard_section_reorder_9062_test.go` and `dashboard_section_cards_test.go` pass unchanged.
- **Test group reordering and its saved layout** — owns the three new files above.
- **Make group headings collapsible with active and waiting markers** and **Save collapsed groups with the dashboard layout** — extended in the Milestone 2 test task: toggle/aria-expanded/no order change, collapse under lock, markers (active, waiting, totals ignored, clears at zero), observer idempotence, collapsed round trip, old snapshot fully expanded, hidden-while-collapsed retained, toggle is a `<button>` with `aria-expanded`, Inbox badge has `data-nav-attention`.
- **Update the in-page layout help for sidebar groups** — static FAQ wording assertion in `sidebar_nav_groups_test.go`.
- **Document sidebar group order and collapse** — docs citation guard in CI; no unit tests.

Success metrics: CI green + existing tests unchanged (behavioural; "none removed or loosened" is a manual diff review); 30-day bug-report window, automated accessibility check and keyboard/screen-reader walkthrough are **Manual — captured in the implementation test plan**; no usage metric by design. Manual reviews: visual/UX review (light/dark, desktop/phone drawer), pointer-drag check in Chromium and Firefox, screen-reader walkthrough — all **Manual — captured in the implementation test plan**.

## Project References

- **Spec:** `20261212145916-d2bcc1da-sidebar-group-reorder` (`spektacular spec file read 20261212145916-d2bcc1da-sidebar-group-reorder`).
- **Design documents:** none referenced by the spec.
- **Repo knowledge entries** (`src/docs/knowledge/` on `v6`): `changelog-fragment-exemptions`, `docs-citation-guard`, `ci-is-the-verdict`, `agent-pane-test-suite-hazard`, `dashboard-feature-flags`.
- **Spek knowledge store:** empty for `hive` at planning time.
- **Repo:** `hive`, root `/data/session-sandbox/workspace/.sessions/71da486976e0/hivecommons/hive`. That checkout is on v5, so implement on a branch from `origin/v6`.
- **Repo docs read:**
  - `src/docs/dashboard-source-layout.md` (generation workflow)
  - `src/docs/dashboard.md:199-207`
  - `src/docs/dashboard-glossary.md:58-75`
  - `src/docs/dashboard-ui-map.md:66`
  - `src/docs/skins-format.md:98-121`
  - `src/docs/skins-layers.md:159-186`
  - `src/docs/adr/0102-dashboard-skins-layers-marketplace.md:32-70`

## Token Management Strategy

| Tier | Token Budget | Agent Strategy |
|------|-------------|----------------|
| Low | ~10k | Single agent, sequential |
| Medium | ~25k | 2-3 parallel agents |
| High | ~50k+ | Parallel analysis, sequential integration |

Total estimate across the ten tasks: ~240k tokens. The one High task (nav-groups module) splits pure core and DOM layer between two agents against the Data Structures interface, then integrates sequentially.

## Migration Notes

- **No data migration.** The two new localStorage keys start absent, which means the default arrangement.
- **Compatibility.** The layout snapshot version stays `1`. Old presets and exports normalise to defaults, and new exports imported into older builds drop the unknown fields.
- **Build.** Regenerate `static/index.html` in every commit that touches `static-src/**`, or `TestIndexHTMLIsGenerated` fails.

## Performance Considerations

- **Moving nodes.** Group nodes move only on start-up, viewer moves, snapshot apply and reset, and only when the order differs. Nothing moves on status frames.
- **Refresh cost.** `navGroupsRefresh` runs at the end of the per-frame `dashboardSortSidebar` and from a `MutationObserver` coalesced to one `requestAnimationFrame`. It reads about 11 groups and their links and writes only changed attributes, which is negligible next to the existing per-frame sidebar work.
- **Observer scope.** The observer filters to `class`, `hidden`, `style` and `data-zero` attributes, without `childList`, so the per-frame re-append of Dashboard links and `#oc-agent-tree.innerHTML` rebuilds don't trigger it. Idempotent writes prevent feedback loops.
- **Storage.** Two small localStorage keys are added; there are no network calls.
