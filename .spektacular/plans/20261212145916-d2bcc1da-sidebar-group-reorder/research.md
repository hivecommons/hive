---
created_date: "2026-12-13"
document_status: final
closed_date: "2026-12-13"
---

# Research: 20261212145916-d2bcc1da-sidebar-group-reorder

All references are `origin/v6` at `a7e30b42f` (fetched 2026-12-13). This worktree is checked out on v5, so read v6 with `git show origin/v6:<path>` and search it with `git grep -n <pat> origin/v6 -- <path>`. Single repo: `hive` (root = this worktree). On v6, `src/pkg/dashboard/static/index.html` is **generated** from `src/pkg/dashboard/static-src/**` (concatenated in `manifest.txt` order), so every source reference below is a static-src path.

## Alternatives considered and rejected

- **Inline the logic into `static-src/js/layout.js`'s one-line functions.** Rejected: the node `.test.js` regex extractors only match multi-line functions that close with `\n    }`, so layout.js one-liners can't be sliced out (`nav_count_delta.test.js:8-13`). Loading layout.js whole runs top-level side effects (`dashboardSeedCollapseDefaults()` and `dashboardMigrateReviewSectionStorage()` at ~layout.js:44-45). The only coverage that actually executes this code is the Go+node harness, which takes a fixed function list (`dashboard_section_reorder_9062_test.go:244`).
- **Persist through the snapshot's `extras` localStorage-key passthrough.** Rejected: extras are opaque strings matched by prefix in two separate filters (`layout.js:76` `dashboardLayoutExtraKeys` and the filter inside `:84` `dashboardNormalizeSnapshot`). There'd be no normalisation of unknown or duplicate ids and no neighbour slotting (spec requirement "Older and unknown saved data"), and equality would compare raw strings.
- **Reorder visually with CSS `order` on the flex-column sidebar instead of moving DOM nodes.** Rejected: visual order would diverge from DOM, tab and screen-reader order, which violates WCAG 2.2 SC 1.3.2 and 2.4.3. The spec aims for WCAG 2.2 AA and requires focus to follow the moved group.
- **Make the static `.oc-nav-label` div itself a `<button>`, or add attributes or children to it in `sidebar.html`.** Rejected: four tests pin that markup byte-for-byte. They are `sidebar_groups_layout_test.go:25` (`<div class="oc-nav-label">([^<]+)</div>`), `discord_help_link_test.go:15`, `dashboard_agents_l6_default_test.go:122` and `review_queue_view_9607_test.go:16-17`. Controls are added at runtime next to or inside the label instead, the way `dashboardEnsureSidebarHandles` (`layout.js:133`) injects grips.
- **Collapse by setting the group's `hidden` attribute or inline `style.display`.** Rejected because both already have owners:
  - `dashboardSortSidebar` (`layout.js:136`) and `hfRenderPinned` (`pinned-filters.js:4`, `#hf-nav-group`) set `group.hidden`.
  - `applyACMMVisibility` (`config-dialog.js:551`, `show(g,'')`) resets inline display on every agent-status SSE frame.

  A collapse class is required instead.
- **Reuse the agent-tree collapse pattern (`ocToggleAgentTree`, agent-detail.js:295; key `hive-agent-tree-collapsed`).** Rejected as the model: its toggle is a `div` with no `aria-expanded` and no button role, and the key isn't part of the snapshot.
- **Re-apply group order on every status frame by hooking `dashboardSortSidebar`.** Rejected for DOM moves: moving a node blurs focus and would break an in-progress drag or keyboard move. Nothing rebuilds `.oc-nav-group` nodes (`ocUpdateSidebarAgents` only replaces `#oc-agent-tree.innerHTML`, sidebar.js:623). Apply order on init and on change only; per-frame work is limited to a cheap state refresh.

## Chosen approach — evidence

- **Snapshot plumbing points** (layout.js):
  - `:77` `dashboardLayoutSnapshot` returns `{v,layout,collapsed,hidden,extras,spans,regions,widgets}`.
  - `:84` `dashboardNormalizeSnapshot` is a whitelist rebuild that drops unknown keys.
  - `:85` `dashboardSnapshotEquals`.
  - `:87` `dashboardLayoutDefaultSnapshot`.
  - `:88-91` presets and the applied marker; `:92` `dashboardUpdateLayoutMenuState` handles "(modified)" and the avatar dot.
  - `:95` `dashboardApplySnapshotState`.
  - `:103` `resetDashboardLayoutToSkin`.
  - `:114` export and `:115` import (normalize, then apply).
  - `:116` `resetDashboardLayout` removes keys by hand, so the new keys must be added. Its confirm text lists what is cleared, and its Undo applies `before`.
  - `DASHBOARD_LAYOUT_SNAPSHOT_VERSION=1` (`:39`).
- **Skins never set group order and "Reset to skin" naturally yields defaults:** `applySkinLayout` (skins.js:117-178) builds `snap={layout,collapsed,hidden,spans,regions,widgets}` with no nav fields and calls `dashboardMarkAppliedLayout('skin',…,snap)` (:176). Normalising absent fields to default therefore makes "Reset to skin" restore the default group arrangement, exactly as the spec says.
- **No server impact:**
  - The viewer snapshot is never POSTed; no code outside layout.js references the snapshot or its keys.
  - The server's `skin.LayoutSnapshot` (`skin/layout.go:25-43`) is output-only, and skin docs decode leniently (no `DisallowUnknownFields`).
  - `skin/skin.schema.json:210-213` has `additionalProperties:false`, so authoring tools would reject a skin `groupOrder`. That matches the non-goal.
- **Lock:**
  - `lock_layout` comes from `config/dashboard_skin_config.go:136-138`, is emitted by `/api/skins` and applied at skins.js:219 → `dashboardSetLayoutLocked` (layout.js:99), which toggles `body.dashboard-layout-locked`.
  - Enforcement today is CSS (`css/skin-layout.css:59-63` hides grips and hide toggles) plus one JS guard in `dashboardStartDrag` (layout.js:141).
  - The sidebar nav drop and keyboard handlers in `initDashboardSidebarLayoutControls` don't check the lock.
- **Display mode:** `hiveDisplayMode` (boot.js:61). `dashboardLayoutWrite` returns early in display mode (layout.js ~:94); copy that guard. `body.ham-chromeless .oc-sidebar{display:none!important}` hides the sidebar there anyway.
- **Keyboard and announcement model to copy:**
  - Card grips (`initDashboardSectionLayout`, layout.js ~:146): Space/Enter pick up or drop with `aria-pressed`, arrows move, Escape → `dashboardRestoreSnapshot`.
  - `dashboardLayoutAnnounce` writes to `#dashboard-layout-live` (topbar.html:149, `aria-live="polite" aria-atomic="true"`).
  - Sidebar grips use Alt+↑/↓ (title "Drag or focus and press Alt+↑/↓ to reorder").
- **Drag-kind isolation precedent:**
  - Dashboard nav-item drag listeners live on `#dashboard-section-nav-group` and only target that group's items, tracked by a closure `dragged` variable.
  - Agent drags are scoped to `#oc-agent-tree` (`_sidebarAttachDragHandlers`, sidebar.js ~:415).
  - Group drag must keep its own state variable and ignore events whose drag state isn't its own, because inner drag events bubble to `#oc-sidebar`.
- **DOM layout:** `#oc-sidebar` children are `.oc-sidebar-logo`, the 11 groups, `#system-gauges`, then `.oc-sidebar-footer`. Insert groups before `#system-gauges`. No code depends on group position (no nth-child or positional lookups).
- **Group ids** (`html/sidebar.html:11-113`):
  - Present: `dashboard-section-nav-group`, `collaborate-nav-group`, `oc-agent-nav-group`, `pull-requests-nav-group`, `usage-nav-group`, `troubleshooting-nav-group`, `help-nav-group`, `community-nav-group`, `hf-nav-group` (starts `hidden`).
  - Missing: Resources (:65) and Intelligence (:70) have no id.
  - Adding `id` right after `class="oc-nav-group"` is compatible with `sidebarGroupStartRE`. The unanchored id capture means no `data-*-id` attribute may precede `id`.
- **Visibility sources a group must tolerate:**
  - `hidden`: set by sort, Filters, sessions, customers and search.
  - Inline display: ACMM.
  - Classes: `xp-nav-hidden` (experience.js:121-152, `display:none!important`), `xp-control-hidden` (`data-ux-tier` items), and `oc-nav-item-hidden` (viewer ⊘: muted, still shown).
  - `dashboardSortSidebar` counts all `.oc-nav-item`, not visible ones, so at L1 beginner the Usage, Pull requests and Troubleshooting headings show with no visible links.
- **Attention badges** (`.badge-count.oc-nav-count`):
  - Zero means the `data-zero` attribute is present (`navCountBind` ~index 30614, `setSidebarCountBadge`, `setSidebarPairBadge`); `[hidden]` means still loading.
  - `.oc-nav-count--waiting` (`#activity-monitor-waiting-badge`) is the attention pill.
  - Projects, Knowledge and Contributors counts are totals, not attention signals.
  - Runs uses `style.display`.
- **Active item:** `ocNavigate` (agent-detail.js:239) moves `.active` to `.oc-nav-item[data-section=…]`. The same pattern appears in `ocSelectAgent`, `openAgentCollapsedTile` and `hfOpenCrossRepo`. There is no scroll-spy.
- **Mobile drawer:** the drawer closes on any `.oc-nav-item` click except `.oc-tree-toggle` and `.oc-sidebar-group-header` (index ~105272). New heading and move controls must be `<button>`s, not `.oc-nav-item`.
- **Name collisions:** "sidebar group" already means user-made agent groups (`.oc-sidebar-group`, `ocToggleSidebarGroup` at sidebar.js:610, key `hive-sidebar-collapsed`, `ocAddSidebarGroup`). The key `hive.sessions.collapsedGroups` exists (sessions.js:27). Use "nav group" naming (`oc-nav-group-*`, `hive.dashboard.navGroup*`).
- **Tests to model:**
  - Go static: `indexHTML(t)` (`clickable_avatars_test.go:12`), `jsFunc` (`acmm_per_repo_ui_test.go:30`), `parseSidebarGroups` (`sidebar_groups_layout_test.go:50`).
  - node:test with `vm`: `skin_layout_apply.test.js:14-157`.
  - Go+node harness: `dashboard_section_reorder_9062_test.go:238-317`.
  - CI runs `node --test src/pkg/dashboard/*.test.js` (v2-ci.yml:975-979), and node 22 is installed for the Go lanes (v2-tests.yml:685-688).
- **Guards:**
  - `csp_inline_handlers_test.go:84`: no `on*=` attributes. Use the dispatcher (`data-action`, `data-arg-types="t"`, `data-keydown-action`, tooltips-dialogs.js:171-260).
  - `webstatic/style_ratchet_test.go:33-39,81`: no new `style=` attributes, raw colours or raw px font-size/padding/radius; use tokens.
  - `TestStyleRatchetRawBreakpoints`: no new raw breakpoints.
  - `.github/scripts/check-inline-js.js`: ESLint `no-undef`.
  - `webstatic/indexgen_test.go:15,42`: artifact parity; every manifest file listed and used.
  - Go file-size ratchet: new `.go` files must stay at or under 800 lines.
- **Pinned substrings to keep:**
  - `dashboard_section_cards_test.go:536-598,648`: `data-nav-order-grip`, `oc-nav-hide-toggle`, `dashboardApplyLayout(layout);dashboardLayoutWrite()`, `Alt+↑/↓`, apply contains `ocUpdateSidebarAgents()`, snapshot `hidden:hidden`, normalize `src.hidden`, reset `dashboardLayoutExtraKeys().forEach` and `localStorage.removeItem(DASHBOARD_LAYOUT_KEY)`.
  - `sidebar_nav_indent_19282_test.go:41-60`: exact selector lists, and no per-group item padding.
  - `customers_ui_test.go:25`, `label_filter_helpers_test.go:158`.

## Files examined

- hive:src/pkg/dashboard/webstatic/indexgen.go:12-19 — index.html is generated from static-src; `make dashboard-gen`; commit both.
- hive:src/pkg/dashboard/webstatic/indexgen_test.go:15,42 — parity test; every manifest entry must be used.
- hive:src/pkg/dashboard/static-src/manifest.txt:3,55,73,89,98,99,104 — sidebar.css, skin-layout.css, sidebar.html, faq.html, layout.js, skins.js, sidebar.js (concatenation order).
- hive:src/pkg/dashboard/static-src/html/sidebar.html:11-115 — 11 groups; Resources (:65) and Intelligence (:70) lack ids; `#system-gauges` follows the groups.
- hive:src/pkg/dashboard/static-src/js/layout.js:28-42 — layout constants and keys.
- hive:src/pkg/dashboard/static-src/js/layout.js:76-95 — extras filter, snapshot, normalize (whitelist), equals, default, presets, applied marker, menu state, write, apply.
- hive:src/pkg/dashboard/static-src/js/layout.js:99,103,110-116 — lock toggle, reset to skin, export viewer, export, import, reset with Undo.
- hive:src/pkg/dashboard/static-src/js/layout.js:129-136 — sidebar home id, nav-item handles, `dashboardSortSidebar` (empty-group hiding).
- hive:src/pkg/dashboard/static-src/js/layout.js:141-147 — `dashboardStartDrag` lock guard; card keyboard reorder; sidebar nav drag and keyboard listeners (`initDashboardSidebarLayoutControls`); DOMContentLoaded init.
- hive:src/pkg/dashboard/static-src/js/skins.js:117-178,219 — skin snapshot without nav fields; marks the applied layout; sets the lock.
- hive:src/pkg/dashboard/static-src/js/sidebar.js:415-470,579-623 — agent drag (scoped to `#oc-agent-tree`); agent-group collapse key; `ocUpdateSidebarAgents` replaces only the tree.
- hive:src/pkg/dashboard/static-src/js/agent-detail.js:239,295 — `ocNavigate` active handling; `ocToggleAgentTree`.
- hive:src/pkg/dashboard/static-src/js/config-dialog.js:551-585 — `applyACMMVisibility` inline display on groups and items, every SSE frame.
- hive:src/pkg/dashboard/static-src/js/experience.js:121-152 — `xp-nav-hidden` on nav items not in the layer.
- hive:src/pkg/dashboard/static-src/js/pinned-filters.js:4 — `hfRenderPinned` toggles `#hf-nav-group.hidden`.
- hive:src/pkg/dashboard/static-src/js/boot.js:61 — `hiveDisplayMode`.
- hive:src/pkg/dashboard/static-src/js/tooltips-dialogs.js:171-260,634-700 — `data-action` dispatcher; `hiveExportViewer` (no schema or size cap).
- hive:src/pkg/dashboard/static-src/html/topbar.html:149 — `#dashboard-layout-live` live region.
- hive:src/pkg/dashboard/static-src/html/faq.html:55-57 — FAQ help text on reorder, hide and reset (links to v5 docs).
- hive:src/pkg/dashboard/static-src/css/sidebar.css:36-60 — `.oc-nav-group`, `.oc-nav-label`, the `--oc-nav-grip-w` gutter, grip and hide-toggle CSS (#19282).
- hive:src/pkg/dashboard/static-src/css/skin-layout.css:59-63 — lock hides grips and hide toggles.
- hive:src/pkg/dashboard/static-src/css/experience.css:5-9 — `xp-nav-hidden` is `display:none!important`.
- hive:src/pkg/dashboard/skin/layout.go:25-43 — server `LayoutSnapshot` is output-only.
- hive:src/pkg/dashboard/skin/skin.go:167-178; skin/skin.schema.json:210-213 — skin layout has no group concept; `additionalProperties:false`.
- hive:src/pkg/config/dashboard_skin_config.go:136-138 — `lock_layout` YAML source.
- hive:src/pkg/dashboard/sidebar_groups_layout_test.go:24-28,50-77,93-143,153,200 — group parser regexes; static order pinned (Filters excluded); Agents tree structure; Help mirrors the topbar menu.
- hive:src/pkg/dashboard/dashboard_section_reorder_9062_test.go:85-97,115,128,238-317 — preamble; static wiring checks; Go+node harness with a fixed function list and fake DOM.
- hive:src/pkg/dashboard/dashboard_section_cards_test.go:440,536-598,648 — pinned snapshot, reset and handle substrings.
- hive:src/pkg/dashboard/sidebar_nav_indent_19282_test.go:11,41-60 — exact CSS selector rules; no per-group padding.
- hive:src/pkg/dashboard/skin_layout_apply.test.js:14-157 — node:test + vm model to copy.
- hive:src/pkg/dashboard/skin_engine_node_test.go:8-16 — optional Go wrapper shape for a `.test.js`.
- hive:src/pkg/dashboard/csp_inline_handlers_test.go:84; webstatic/style_ratchet_test.go:33-39,81,201 — CSP and style guards.
- hive:.github/workflows/v2-ci.yml:975-979,1018-1023; v2-tests.yml:574-585,685-688; dashboard-lint.yml — where node tests, Go dashboard lanes and inline-JS lint run.
- hive:src/docs/dashboard.md:57,199-207 — layout docs (reorder, presets, export/import, reset, collapse, hide).
- hive:src/docs/dashboard-glossary.md:58-75 — sidebar group table; ":75 reordering only affects the Dashboard group" needs updating.
- hive:src/docs/dashboard-ui-map.md:66,76 — mentions reordering the Dashboard group.
- hive:src/docs/skins-format.md:106-121; skins-layers.md:159-161,186 — skin layout fields and `lock_layout` description.
- hive:src/scripts/check-docs-citations.py:169 — scans all src/docs `*.md`; no doc cites layout.js, sidebar.html or skins.js by line.
- hive:changelog.d/README.md; changelog.d/added-collaborate-sidebar-group.md — fragment format precedent.

## External references

- WCAG 2.2 SC 2.5.7 Dragging Movements — a single-pointer alternative to drag (the move buttons).
- WCAG 2.2 SC 1.3.2 Meaningful Sequence and 2.4.3 Focus Order — why order is changed in the DOM rather than with CSS `order`.
- WAI-ARIA Authoring Practices, Disclosure pattern — a heading button with `aria-expanded` for collapse.
- WCAG 2.2 SC 4.1.3 Status Messages — live-region announcements for move results.

## Prior plans / specs consulted

- None. `spektacular plan file list` and `spec file list` show only this spec; the spek knowledge store is empty.
- Repo knowledge entries (`src/docs/knowledge/` on v6) applied:
  - `changelog-fragment-exemptions`: the fragment goes in root `changelog.d/`, single bullet; `*_test.go` and `src/docs/` are exempt.
  - `docs-citation-guard`: static/ edits trigger the guard; run `--fix` only when CI reports drift.
  - `agent-pane-test-suite-hazard` and `ci-is-the-verdict`: never run dashboard tests locally.
  - `dashboard-feature-flags`: `experiment_lab` gates the Experiment Lab link.

## Open assumptions

- `origin/v6` at `a7e30b42f` is representative of the branch at implementation time. If static-src paths or the functions named above have moved, the implement workflow must re-locate them before editing.
- No code outside layout.js reads `hive.layout.presets` or `hive.layout.applied` (verified by grep of `static-src/js`); new snapshot fields are invisible elsewhere.
- Node 22 stays installed in the `pkg/dashboard` Go test lanes, so node-gated Go tests execute in CI (v2-tests.yml:685-688).
- The Agents group is always shown, as `dashboardSortSidebar` forces today. It is never treated as hidden for move-skipping.

## Drafting assumptions

### Chosen direction: self-contained nav-groups module + snapshot fields (architecture)
- **Decision**: Implement in a new `static-src/js/nav-groups.js` (pure core + DOM layer), hook it into `static-src/js/layout.js`'s snapshot/normalize/equals/apply/reset with `typeof` guards, and store `navGroupOrder` + `navGroupsCollapsed` as new snapshot fields with their own localStorage keys. Key trade-offs: default order read from static markup (no duplicate list); additive fields with snapshot version kept at 1; DOM moves (not CSS `order`); collapse via class; runtime-injected `<button>` controls so pinned label markup stays byte-identical.
- **Rationale**: Unit-testable under `node --test` + `vm` like `skin_layout_apply.test.js`; whitelist-based snapshot plumbing gives presets/export/import/reset/modified for free; satisfies WCAG focus/sequence; avoids breaking four markup-pinning tests and the per-frame visibility code.
- **Rejected**: inline one-liners in layout.js (untestable by existing extractors); `extras` passthrough (no normalisation/neighbour slotting); CSS `order` (a11y); converting the static label into a button (breaks pinned tests). See research.md alternatives.

### Work from origin/v6 at a7e30b42f (discovery)
- **Decision**: All research used the `origin/v6` ref; the implementation must branch from `v6`, not from this v5 worktree.
- **Rationale**: The spec constrains the work to the v6 sidebar; v5's sidebar and layout code differ.
- **Rejected**: Planning against v5 files in the working tree.

### "Attention count" means explicit attention badges only (architecture)
- **Decision**: The waiting marker on a collapsed heading lights for a visible, non-zero badge that is an attention signal: `.oc-nav-count--waiting` and badges opted in with a `data-nav-attention` attribute (initially the Inbox badge). Totals such as Projects, Knowledge and Contributors counts never light it.
- **Rationale**: The spec says "attention count"; count totals are always non-zero and would make the marker meaningless.
- **Rejected**: Any non-zero `.oc-nav-count` (always lit); only the waiting pill (would miss Inbox).

### Groups with no visible links are hidden (architecture)
- **Decision**: A group (except Agents) with no visible link is treated as hidden and its heading is hidden too, in addition to groups with `hidden` or `display:none`. Today `dashboardSortSidebar` counts all items, so at L1 beginner the Usage, Pull requests and Troubleshooting headings show with nothing under them.
- **Rationale**: The spec's "Hidden groups keep their place" requirement describes groups left empty by feature flags, maturity level, experience tier, policy or hidden links as "not shown"; moves must skip them and positions must count only visible groups, which needs one consistent visibility test.
- **Rejected**: Keeping bare headings visible but skipping them in moves (inconsistent: a visible heading you cannot move past or onto).

### Layout lock covers interactive reordering only (architecture)
- **Decision**: With `lock_layout` on, group grips, move buttons, drag and keyboard reordering are disabled; applying a preset, importing a layout or resetting still sets group order, as it already does for section order today.
- **Rationale**: Matches the spec's wording (grips and move controls unavailable, order cannot be changed by keyboard) and the existing behaviour of the lock for sections.
- **Rejected**: Blocking preset/import/reset under lock (changes existing lock semantics beyond the spec).

### Focus leaving a picked-up grip commits the move (architecture)
- **Decision**: If focus leaves a group grip while it is picked up, the current position is kept and saved, as if dropped.
- **Rationale**: Mirrors section cards, where each keyboard step is already saved and focusout ends the move; avoids a silently reverted order.
- **Rejected**: Reverting on blur (surprising after visible moves).

### Marker refresh via MutationObserver plus the per-frame hook (architecture)
- **Decision**: Heading state (hidden-empty, end-button disabling, active and waiting markers) refreshes idempotently from a `MutationObserver` on `#oc-sidebar` (attributes `class`, `hidden`, `style`, `data-zero`, coalesced to one animation frame) and from the end of `dashboardSortSidebar`.
- **Rationale**: Active links and badges are set by many functions (`ocNavigate`, `ocSelectAgent`, `navCountBind`, `setSidebarCountBadge`, …); observing attributes catches all of them without editing each.
- **Rejected**: Hooking every active/badge writer (fragile); per-frame only (markers lag up to one frame and miss non-frame updates).

### Snapshot version stays 1 (architecture)
- **Decision**: Do not bump `DASHBOARD_LAYOUT_SNAPSHOT_VERSION`.
- **Rationale**: Fields are additive; old builds' whitelist normalisation drops them; absent fields mean default, so both directions stay compatible (spec constraint on existing presets/exports).
- **Rejected**: Version 2 with a migration (no data to migrate; risks old builds rejecting new exports).


### Viewer-hidden links never empty a group (verification)
- **Decision**: A group whose links are all hidden by the viewer (⊘) stays visible, because v6 keeps viewer-hidden rows in the sidebar, muted and clickable to unhide. Only links that are actually not rendered (feature flags, ACMM, experience layers, `hidden`) count towards a group being empty.
- **Rationale**: The spec lists the viewer's hidden links among the reasons a group can be left empty. Under v6's existing hide behaviour they never leave a group empty, and hiding such a group would remove the only in-sidebar way to unhide those sections.
- **Rejected**: Treating muted rows as invisible, which would strand hidden sections with no unhide control in the sidebar.

### Display/kiosk mode hides the sidebar, so the arrangement is checked in the DOM (verification)
- **Decision**: The saved arrangement is applied at start-up in every mode, including display and kiosk, where the existing chromeless styles hide the sidebar. The display-mode acceptance criterion is verified by the arrangement applied to the DOM and by storage being unchanged after leaving display mode.
- **Rationale**: Display and kiosk hide `#oc-sidebar` entirely today; the spec's requirement is that the saved arrangement is used and nothing is saved there.
- **Rejected**: Forcing the sidebar visible in display mode, which is out of scope and changes display-mode chrome.

## Rehydration cues

- `spektacular spec file read 20261212145916-d2bcc1da-sidebar-group-reorder`
- `git fetch origin v6 && git show origin/v6:src/pkg/dashboard/static-src/js/layout.js | sed -n '28,147p' | cut -c1-600`
- `git show origin/v6:src/pkg/dashboard/static-src/html/sidebar.html | sed -n '1,120p'`
- `git show origin/v6:src/pkg/dashboard/sidebar_groups_layout_test.go`
- `git show origin/v6:src/pkg/dashboard/dashboard_section_reorder_9062_test.go | sed -n '80,320p'`
- `git show origin/v6:src/pkg/dashboard/skin_layout_apply.test.js | sed -n '1,80p'`
- `git show origin/v6:src/docs/dashboard-source-layout.md | sed -n '1,30p'` (generation workflow)
- `git show origin/v6:src/pkg/dashboard/static-src/js/skins.js | sed -n '115,225p'`
