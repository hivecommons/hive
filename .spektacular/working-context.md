# Working context: sidebar-group-reorder (spec 20261212145916-d2bcc1da-sidebar-group-reorder)

## Request (user's words)
"Write a v6 spek for letting each user reorder the top-level groups in Hive's dashboard left sidebar—for example Dashboard, Collaborate, Agents, Resources, and Usage." Dashboard items can already be reordered, but top-level groups have a fixed order. "Propose a design that lets users reorder those groups without accidentally moving links between groups or breaking current navigation." Cover persistence and integration with saved layout presets, reset, import/export; behavior when groups are hidden or feature-disabled; accessible drag-and-drop plus keyboard controls. Include acceptance criteria and focused tests. "Surface design choices for review—do not implement yet."

## Target
- Branch `v6` (worktree is on v5; v6 sidebar differs). File: `src/pkg/dashboard/static/index.html` on origin/v6 (single-file UI, ~107k lines).
- v5's dashboardSortSidebar flattened all section links into the Dashboard group; v6 fixed that (only Dashboard-group items get grips; items in own groups stay).

## v6 facts found
- 11 `.oc-nav-group`s in order: Dashboard (#dashboard-section-nav-group), Collaborate (#collaborate-nav-group), Agents (#oc-agent-nav-group), Resources (no id), Intelligence (no id), Pull requests (#pull-requests-nav-group), Usage (#usage-nav-group), Troubleshooting (#troubleshooting-nav-group), Help (#help-nav-group), Community (#community-nav-group), Filters (#hf-nav-group, hidden unless pinned filters).
- Section order: localStorage `hive.dashboard.layout` {v:1,main:[...]}; DASHBOARD_LAYOUT_TEMPLATE; dashboardLayoutNormalize slots missing ids next to template neighbour (#9426).
- Snapshot (dashboardLayoutSnapshot) = {v, layout, collapsed, hidden, extras, spans, regions, widgets}; used by presets (`hive.layout.presets`, limit 5), applied marker (`hive.layout.applied`, kinds default/preset/custom/skin), export/import JSON, resetDashboardLayout (confirm + Undo toast), resetDashboardLayoutToSkin, dashboardSnapshotEquals for "(modified)".
- Sidebar grips: `.oc-nav-drag-handle` data-nav-order-grip="dashboard" (HTML5 drag + Alt+↑/↓); agent grips data-nav-order-grip="agent". Card grips: Space pick up, arrows, Space/Enter drop, Esc cancel. Live region `#dashboard-layout-live`.
- Visibility layers: feature flags (sessions/customers/experiment_lab via dashboardFeatureSectionHidden), ACMM gates (applyACMMVisibility), experience tiers (`data-ux-tier`, `xp-control-hidden` / `xp-section-hidden`), viewer hide ⊘ (`hive.dashboard.hiddenSections`), empty-group auto-hide in dashboardSortSidebar. Display/kiosk mode skips layout writes (hiveDisplayMode).
- Skin owner policy `lock_layout` → body.dashboard-layout-locked → grips disabled (dashboardSetLayoutLocked).
- Tests: Go static-markup tests (e.g. sidebar_groups_layout_test.go parses groups), JS *.test.js run via *_node_test.go wrappers. Per AGENTS.md CI runs tests, not agents.
- /api/sidebar (/data/sidebar.json) is server-global agent-group config, not per-user layout.

## Decisions (user answers, 2026-12-12)
- Scope: ALL groups reorderable (incl. Agents, Help, Community, Filters); none pinned.
- Persistence: new `groupOrder` field IN the layout snapshot (presets, export/import, reset, modified-state). Older snapshot without the field → default group order on apply/import.
- Skins: `lock_layout` also locks group reorder; skin-authored group order is a non-goal.
- Name: sidebar-group-reorder.
- My stated defaults (unobjected): group order affects sidebar only, never main card order; links never cross groups; hidden/feature-disabled groups keep saved slot, keyboard moves skip them; unknown ids dropped, new groups slot by template neighbour; Resources/Intelligence get stable ids.
- Interaction (answer 2026-12-12): header grip (drag + Space/arrows/Enter/Esc + Alt+↑/↓) PLUS hover/focus "Move up"/"Move down" buttons as the WCAG 2.5.7 single-pointer alternative; all inline in the sidebar.
- Reset (answer): full "Reset layout to default" only (+ its Undo); no sidebar-only reset.
- Scope change (user, at overview): ADD collapsible sidebar groups (fold to heading) to this spec; hiding whole groups stays out. Defaults stated: all expanded initially; collapsed state in snapshot; active/attention marker on collapsed heading; allowed under lock_layout; "All agents" tree toggle unchanged. Spec name kept.
- Requirements confirmed by user (18 items) 2026-12-12.
- Acceptance criteria confirmed (20 items) 2026-12-12.
- Constraints confirmed (4). Browser-local/no server change and WCAG 2.2 AA kept as Technical Approach direction, not constraints.
- Technical approach confirmed (9 steers) 2026-12-12; no design sources declared, no design doc offered.
- Success metrics confirmed (quality/regression only; no usage metric by design).
- Non-goals confirmed (8).
- Verification: applied 11 reviewer fixes (reset-to-skin → default groups; docs req+AC; Alt+↑/↓ named in TA; AC12 different browser only; AC5 'next to'; TA/non-goal dedup). Dropped 6 findings that re-litigated user decisions.
- Spec written to store (draft status) 2026-12-12; working dir removed.
- Split check: no offer. Reorder and collapse could ship alone, but user explicitly chose collapse 'in this spec' over 'separate spec'.
