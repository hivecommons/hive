---
tags: [dashboard, layout, lock, skins, v6]
---

# The v6 dashboard layout lock is mostly CSS: new reorder controls need their own JS check

On the `v6` dashboard, a skin's `lock_layout` reaches the page as the body class `dashboard-layout-locked`, set by `dashboardSetLayoutLocked` in `src/pkg/dashboard/static-src/js/layout.js`. Almost all of the enforcement is in CSS: `static-src/css/skin-layout.css` hides the section grips, the sidebar link drag handles and the hide toggles while the class is set.

There is only one JavaScript guard, in `dashboardStartDrag`, which covers section-card drags. So, as of `origin/v6` `a7e30b42f`:

- the sidebar link `dragover`/`drop` handlers in `initDashboardSidebarLayoutControls` don't check the lock;
- layout presets, import and "Reset layout to default" still apply while the layout is locked.

**How to avoid the trap:** any new reorder or move control (keyboard handler, drag handler, button action) must check `document.body.classList.contains('dashboard-layout-locked')` itself and refuse the move. It must not rely on its control being hidden, because keyboard shortcuts, programmatic calls and other drag sources still reach the handler. Add new controls to the lock CSS in a separate rule as well. Whether presets, import and reset should also honour the lock is a product decision: don't change it as a side effect of adding a control.

Found while planning sidebar group reorder (plan `20261212145916-d2bcc1da-sidebar-group-reorder`).
