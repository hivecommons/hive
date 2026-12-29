    // ── Sidebar top-level nav groups: order, collapse and heading controls ──
    // Keyed by stable .oc-nav-group ids (#23546). Persisted in localStorage
    // (never in display mode) and carried in the dashboard layout snapshot
    // (js/layout.js) as navGroupOrder and navGroupCollapsed, so presets,
    // export/import, reset with undo and reset to skin cover them (#23545).
    // Hidden groups keep their saved position and collapsed state and are
    // skipped by every move. When body.dashboard-layout-locked is set, the
    // heading grip and move buttons are unavailable and no move happens;
    // collapsing and expanding still work.
    var NAV_GROUPS_ORDER_KEY = 'hive.dashboard.navGroupsOrder';
    var NAV_GROUPS_ORDER_VERSION = 1;
    var NAV_GROUPS_COLLAPSED_KEY = 'hive.dashboard.navGroupsCollapsed';
    var NAV_GROUPS_COLLAPSED_VERSION = 1;
    var NAV_GROUP_DEFAULT_ORDER = [
      'dashboard-section-nav-group',
      'collaborate-nav-group',
      'oc-agent-nav-group',
      'resources-nav-group',
      'intelligence-nav-group',
      'pull-requests-nav-group',
      'usage-nav-group',
      'troubleshooting-nav-group',
      'help-nav-group',
      'community-nav-group',
      'hf-nav-group'
    ];
    var _navGroupsRefreshing = false;
    var _navGroupsDisplayOrder = null;
    var _navGroupsDisplayCollapsed = null;
    var _navGroupsObserver = null;
    // Pointer drag of a group heading. Kept apart from the link drags in
    // js/layout.js and js/sidebar.js: those only act on their own drag state,
    // and this one only on _navGroupsDragId, so a link can never land between
    // groups and a group can never land inside a link list.
    var _navGroupsDragId = null;
    var _navGroupsDragDropped = false;
    // Keyboard pick-up from a heading grip: {id, snapshot} while carried.
    var _navGroupsKeyboard = null;
    var _navGroupsMoving = false;

    function navGroupsSidebarEl() {
      return typeof document !== 'undefined' ? document.getElementById('oc-sidebar') : null;
    }

    function navGroupsAllElements() {
      var sidebar = navGroupsSidebarEl();
      if (!sidebar || !sidebar.querySelectorAll) return [];
      return Array.prototype.filter.call(sidebar.querySelectorAll('.oc-nav-group'), function(el) {
        return !!(el && el.id);
      });
    }

    function navGroupsDefaultOrder() {
      var out = NAV_GROUP_DEFAULT_ORDER.slice();
      navGroupsAllElements().forEach(function(el) {
        if (out.indexOf(el.id) < 0) out.push(el.id);
      });
      return out;
    }

    // Drop unknown or duplicate group ids and slot any group missing from the
    // saved list directly after its preceding default neighbour (matching
    // dashboardLayoutNormalize in js/layout.js).
    function navGroupsNormalizeOrder(saved, defaultOrder) {
      var tpl = (Array.isArray(defaultOrder) && defaultOrder.length) ? defaultOrder.slice() : navGroupsDefaultOrder();
      var valid = {}, seen = {}, out = [];
      tpl.forEach(function(id) { valid[id] = true; });
      var raw = Array.isArray(saved)
        ? saved
        : (saved && typeof saved === 'object' && Array.isArray(saved.order) ? saved.order : []);
      raw.forEach(function(id) {
        if (typeof id !== 'string' || !valid[id] || seen[id]) return;
        seen[id] = true;
        out.push(id);
      });
      tpl.forEach(function(id, i) {
        if (seen[id]) return;
        seen[id] = true;
        var at = -1;
        for (var j = i - 1; j >= 0 && at < 0; j--) {
          at = out.indexOf(tpl[j]);
        }
        if (at >= 0) {
          out.splice(at + 1, 0, id);
          return;
        }
        var before = out.length;
        for (var k = i + 1; k < tpl.length; k++) {
          var idx = out.indexOf(tpl[k]);
          if (idx >= 0) {
            before = idx;
            break;
          }
        }
        out.splice(before, 0, id);
      });
      return out;
    }

    function navGroupsOrdersEqual(a, b, defaultOrder) {
      var na = navGroupsNormalizeOrder(a, defaultOrder);
      var nb = navGroupsNormalizeOrder(b, defaultOrder);
      if (na.length !== nb.length) return false;
      for (var i = 0; i < na.length; i++) {
        if (na[i] !== nb[i]) return false;
      }
      return true;
    }

    function navGroupsIsDisplayMode() {
      return !!(typeof window !== 'undefined' && window.hiveDisplayMode && window.hiveDisplayMode());
    }

    function navGroupsIsLocked() {
      return !!(typeof document !== 'undefined' && document.body && document.body.classList && document.body.classList.contains('dashboard-layout-locked'));
    }

    function navGroupsReadOrder(defaultOrder) {
      if (navGroupsIsDisplayMode() && Array.isArray(_navGroupsDisplayOrder)) {
        return navGroupsNormalizeOrder(_navGroupsDisplayOrder, defaultOrder);
      }
      try {
        var raw = localStorage.getItem(NAV_GROUPS_ORDER_KEY);
        if (!raw) return navGroupsNormalizeOrder(null, defaultOrder);
        return navGroupsNormalizeOrder(JSON.parse(raw), defaultOrder);
      } catch (e) {
        return navGroupsNormalizeOrder(null, defaultOrder);
      }
    }

    function navGroupsWriteOrder(order, defaultOrder) {
      var tpl = (Array.isArray(defaultOrder) && defaultOrder.length) ? defaultOrder.slice() : navGroupsDefaultOrder();
      var normalized = navGroupsNormalizeOrder(order, tpl);
      if (navGroupsIsDisplayMode()) {
        _navGroupsDisplayOrder = normalized;
        return false;
      }
      try {
        if (navGroupsOrdersEqual(normalized, tpl, tpl)) {
          localStorage.removeItem(NAV_GROUPS_ORDER_KEY);
        } else {
          localStorage.setItem(NAV_GROUPS_ORDER_KEY, JSON.stringify({ v: NAV_GROUPS_ORDER_VERSION, order: normalized }));
        }
      } catch (e) {}
      if (typeof dashboardUpdateLayoutMenuState === 'function') dashboardUpdateLayoutMenuState();
      return true;
    }

    // Collapsed groups as a map of group id -> true. Accepts the stored
    // {v, collapsed: [...]} shape, a bare id array, or an id -> bool map, and
    // drops unknown and duplicate ids.
    function navGroupsNormalizeCollapsed(saved, defaultOrder) {
      var tpl = (Array.isArray(defaultOrder) && defaultOrder.length) ? defaultOrder : navGroupsDefaultOrder();
      var out = {};
      var raw = [];
      if (Array.isArray(saved)) raw = saved;
      else if (saved && typeof saved === 'object' && Array.isArray(saved.collapsed)) raw = saved.collapsed;
      else if (saved && typeof saved === 'object') raw = Object.keys(saved).filter(function(k) { return saved[k] === true; });
      raw.forEach(function(id) {
        if (typeof id === 'string' && tpl.indexOf(id) >= 0) out[id] = true;
      });
      return out;
    }

    function navGroupsReadCollapsed(defaultOrder) {
      if (navGroupsIsDisplayMode() && _navGroupsDisplayCollapsed) {
        return navGroupsNormalizeCollapsed(_navGroupsDisplayCollapsed, defaultOrder);
      }
      try {
        var raw = localStorage.getItem(NAV_GROUPS_COLLAPSED_KEY);
        if (!raw) return {};
        return navGroupsNormalizeCollapsed(JSON.parse(raw), defaultOrder);
      } catch (e) {
        return {};
      }
    }

    function navGroupsWriteCollapsed(collapsed, defaultOrder) {
      var normalized = navGroupsNormalizeCollapsed(collapsed, defaultOrder);
      if (navGroupsIsDisplayMode()) {
        _navGroupsDisplayCollapsed = normalized;
        return false;
      }
      var ids = navGroupsNormalizeOrder(null, defaultOrder).filter(function(id) { return normalized[id]; });
      try {
        if (!ids.length) localStorage.removeItem(NAV_GROUPS_COLLAPSED_KEY);
        else localStorage.setItem(NAV_GROUPS_COLLAPSED_KEY, JSON.stringify({ v: NAV_GROUPS_COLLAPSED_VERSION, collapsed: ids }));
      } catch (e) {}
      if (typeof dashboardUpdateLayoutMenuState === 'function') dashboardUpdateLayoutMenuState();
      return true;
    }

    function navGroupItemVisible(item) {
      if (!item) return false;
      if (item.hidden || (item.hasAttribute && item.hasAttribute('hidden'))) return false;
      if (item.style && item.style.display === 'none') return false;
      if (item.classList && (
        item.classList.contains('xp-nav-hidden') ||
        item.classList.contains('one-nav-off') ||
        item.classList.contains('hive-skin-hidden') ||
        item.classList.contains('dashboard-section-hidden')
      )) {
        return false;
      }
      return true;
    }

    function navGroupHasVisibleLinks(group) {
      if (!group || !group.querySelectorAll) return false;
      var items = group.querySelectorAll('.oc-nav-item');
      for (var i = 0; i < items.length; i++) {
        if (navGroupItemVisible(items[i])) return true;
      }
      return false;
    }

    function navGroupIsVisible(groupOrId) {
      var group = typeof groupOrId === 'string'
        ? (typeof document !== 'undefined' ? document.getElementById(groupOrId) : null)
        : groupOrId;
      if (!group) return false;
      if (group.hidden || (group.hasAttribute && group.hasAttribute('hidden'))) return false;
      if (group.style && group.style.display === 'none') return false;
      return navGroupHasVisibleLinks(group);
    }

    function navGroupLabelText(group) {
      if (!group || !group.querySelector) return 'group';
      var titleEl = group.querySelector('.oc-nav-group-title');
      if (titleEl && titleEl.textContent) return titleEl.textContent.trim();
      var labelEl = group.querySelector('.oc-nav-label');
      if (labelEl && labelEl.textContent) return labelEl.textContent.trim();
      return group.id || 'group';
    }

    function navGroupEnsureHeadingControls(group) {
      if (!group || !group.id || !group.querySelector || typeof document === 'undefined' || !document.createElement) return;
      var label = group.querySelector('.oc-nav-label');
      if (!label) return;
      var hasGrip = !!label.querySelector('.oc-nav-group-drag-handle');
      var hasUp = !!label.querySelector('[data-nav-group-move="up"]');
      var hasDown = !!label.querySelector('[data-nav-group-move="down"]');
      var hasToggle = !!label.querySelector('[data-nav-group-toggle]');
      if (label.getAttribute('data-nav-group-heading') === group.id && hasGrip && hasUp && hasDown && hasToggle) return;

      var labelText = navGroupLabelText(group);
      label.textContent = '';
      label.setAttribute('data-nav-group-heading', group.id);

      var grip = document.createElement('button');
      grip.type = 'button';
      grip.className = 'oc-nav-group-drag-handle';
      grip.draggable = true;
      grip.setAttribute('data-nav-group-grip', group.id);
      grip.setAttribute('data-stop', '1');
      grip.setAttribute('aria-label', 'Move ' + labelText + ' group');
      grip.setAttribute('aria-pressed', 'false');
      grip.title = 'Drag to move the ' + labelText + ' group, or press Space, then ↑/↓, then Space to drop (Escape cancels). Alt+↑/↓ moves it one step.';
      grip.textContent = '⠿';

      // The heading itself is the collapse control: a real button with
      // aria-expanded, separate from the grip so toggling never moves a group.
      var toggle = document.createElement('button');
      toggle.type = 'button';
      toggle.className = 'oc-nav-group-toggle';
      toggle.setAttribute('data-nav-group-toggle', group.id);
      toggle.setAttribute('data-stop', '1');
      toggle.setAttribute('aria-expanded', 'true');
      toggle.setAttribute('aria-label', labelText + ' group');
      toggle.title = 'Collapse the ' + labelText + ' group';

      var chevron = document.createElement('span');
      chevron.className = 'oc-nav-group-chevron';
      chevron.setAttribute('aria-hidden', 'true');
      chevron.textContent = '▾';

      var titleSpan = document.createElement('span');
      titleSpan.className = 'oc-nav-group-title';
      titleSpan.textContent = labelText;

      var activeMarker = document.createElement('span');
      activeMarker.className = 'oc-nav-group-marker oc-nav-group-marker--active';
      activeMarker.setAttribute('data-nav-group-marker', 'active');
      activeMarker.setAttribute('aria-hidden', 'true');
      activeMarker.title = 'The page you are on is in this group';
      activeMarker.hidden = true;
      activeMarker.textContent = '●';

      var waitingMarker = document.createElement('span');
      waitingMarker.className = 'oc-nav-group-marker oc-nav-group-marker--waiting';
      waitingMarker.setAttribute('data-nav-group-marker', 'waiting');
      waitingMarker.setAttribute('aria-hidden', 'true');
      waitingMarker.title = 'Something in this group is waiting for you';
      waitingMarker.hidden = true;
      waitingMarker.textContent = '!';

      toggle.appendChild(chevron);
      toggle.appendChild(titleSpan);
      toggle.appendChild(activeMarker);
      toggle.appendChild(waitingMarker);

      var controls = document.createElement('span');
      controls.className = 'oc-nav-group-controls';

      var upBtn = document.createElement('button');
      upBtn.type = 'button';
      upBtn.className = 'oc-nav-group-move-btn';
      upBtn.setAttribute('data-nav-group-move', 'up');
      upBtn.setAttribute('data-nav-group-id', group.id);
      upBtn.setAttribute('data-stop', '1');
      upBtn.setAttribute('aria-label', 'Move ' + labelText + ' group up');
      upBtn.title = 'Move ' + labelText + ' group up';
      upBtn.textContent = '↑';

      var downBtn = document.createElement('button');
      downBtn.type = 'button';
      downBtn.className = 'oc-nav-group-move-btn';
      downBtn.setAttribute('data-nav-group-move', 'down');
      downBtn.setAttribute('data-nav-group-id', group.id);
      downBtn.setAttribute('data-stop', '1');
      downBtn.setAttribute('aria-label', 'Move ' + labelText + ' group down');
      downBtn.title = 'Move ' + labelText + ' group down';
      downBtn.textContent = '↓';

      controls.appendChild(upBtn);
      controls.appendChild(downBtn);
      label.appendChild(grip);
      label.appendChild(toggle);
      label.appendChild(controls);
    }

    // ── Collapse and its markers ──
    function navGroupHasActiveItem(group) {
      if (!group || !group.querySelectorAll) return false;
      var items = group.querySelectorAll('.oc-nav-item');
      for (var i = 0; i < items.length; i++) {
        if (items[i].classList && items[i].classList.contains('active') && navGroupItemVisible(items[i])) return true;
      }
      return false;
    }

    // A count is waiting when it is shown and non-zero: not hidden, not
    // display:none, not marked data-zero, and carrying a non-zero digit.
    function navGroupCountIsWaiting(el) {
      if (!el) return false;
      if (el.hidden || (el.hasAttribute && (el.hasAttribute('hidden') || el.hasAttribute('data-zero')))) return false;
      if (el.style && el.style.display === 'none') return false;
      return /[1-9]/.test(String(el.textContent || ''));
    }

    function navGroupHasWaitingItem(group) {
      if (!group || !group.querySelectorAll) return false;
      var items = group.querySelectorAll('.oc-nav-item');
      for (var i = 0; i < items.length; i++) {
        if (!navGroupItemVisible(items[i]) || !items[i].querySelectorAll) continue;
        var counts = items[i].querySelectorAll('.oc-nav-count');
        for (var j = 0; j < counts.length; j++) {
          if (navGroupCountIsWaiting(counts[j])) return true;
        }
      }
      return false;
    }

    function navGroupIsCollapsed(group) {
      return !!(group && group.classList && group.classList.contains('oc-nav-group-collapsed'));
    }

    // Markers only show on a collapsed heading: an expanded group already
    // shows its active link and its counts.
    function navGroupsSyncMarkers() {
      navGroupsAllElements().forEach(function(group) {
        if (!group.querySelector) return;
        var collapsed = navGroupIsCollapsed(group);
        var active = collapsed && navGroupHasActiveItem(group);
        var waiting = collapsed && navGroupHasWaitingItem(group);
        var activeMarker = group.querySelector('[data-nav-group-marker="active"]');
        var waitingMarker = group.querySelector('[data-nav-group-marker="waiting"]');
        if (activeMarker) activeMarker.hidden = !active;
        if (waitingMarker) waitingMarker.hidden = !waiting;
        if (group.setAttribute && group.removeAttribute) {
          if (active) group.setAttribute('data-nav-group-active', 'true');
          else group.removeAttribute('data-nav-group-active');
          if (waiting) group.setAttribute('data-nav-group-waiting', 'true');
          else group.removeAttribute('data-nav-group-waiting');
        }
        var toggle = group.querySelector('[data-nav-group-toggle]');
        if (toggle) {
          var name = navGroupLabelText(group) + ' group';
          if (active) name += ', contains the page you are on';
          if (waiting) name += ', something is waiting';
          toggle.setAttribute('aria-label', name);
        }
      });
    }

    function navGroupsApplyCollapsed(collapsed) {
      var map = collapsed || {};
      navGroupsAllElements().forEach(function(group) {
        var isCollapsed = !!map[group.id];
        if (group.classList) group.classList.toggle('oc-nav-group-collapsed', isCollapsed);
        var toggle = group.querySelector ? group.querySelector('[data-nav-group-toggle]') : null;
        if (toggle) {
          toggle.setAttribute('aria-expanded', isCollapsed ? 'false' : 'true');
          toggle.title = (isCollapsed ? 'Expand' : 'Collapse') + ' the ' + navGroupLabelText(group) + ' group';
          var chevron = toggle.querySelector ? toggle.querySelector('.oc-nav-group-chevron') : null;
          if (chevron) chevron.textContent = isCollapsed ? '▸' : '▾';
        }
      });
      navGroupsSyncMarkers();
    }

    // Collapse or expand one group (toggle when collapsed is undefined).
    // Allowed under the layout lock; never changes the group order.
    function navGroupsSetCollapsed(groupId, collapsed) {
      var group = typeof document !== 'undefined' ? document.getElementById(groupId) : null;
      if (!group) return false;
      var map = navGroupsReadCollapsed();
      var next = collapsed === undefined ? !map[groupId] : !!collapsed;
      if (next) map[groupId] = true;
      else delete map[groupId];
      navGroupsQuiet(function() {
        navGroupsWriteCollapsed(map);
        navGroupsApplyCollapsed(navGroupsReadCollapsed());
      });
      navGroupsAnnounce(navGroupLabelText(group) + ' group ' + (next ? 'collapsed.' : 'expanded.'));
      return true;
    }

    function navGroupsCurrentDomOrder() {
      return navGroupsAllElements().map(function(g) { return g.id; });
    }

    function navGroupsApplyOrder(order) {
      var sidebar = navGroupsSidebarEl();
      if (!sidebar) return;
      var normalized = navGroupsNormalizeOrder(order);
      if (navGroupsOrdersEqual(navGroupsCurrentDomOrder(), normalized, normalized)) return;
      var gauges = typeof document !== 'undefined' ? document.getElementById('system-gauges') : null;
      var footer = sidebar.querySelector ? sidebar.querySelector('.oc-sidebar-footer') : null;
      var anchor = (gauges && gauges.parentElement === sidebar)
        ? gauges
        : ((footer && footer.parentElement === sidebar) ? footer : null);
      normalized.forEach(function(id) {
        var el = typeof document !== 'undefined' ? document.getElementById(id) : null;
        if (!el || el.parentElement !== sidebar) return;
        if (anchor) sidebar.insertBefore(el, anchor);
        else sidebar.appendChild(el);
      });
    }

    function navGroupsSyncVisibility() {
      navGroupsAllElements().forEach(function(group) {
        var visible = navGroupHasVisibleLinks(group);
        group.hidden = !visible;
        if (group.setAttribute && group.removeAttribute) {
          if (visible) group.removeAttribute('hidden');
          else group.setAttribute('hidden', '');
        }
      });
    }

    function navGroupsSyncControls() {
      var locked = navGroupsIsLocked();
      var groups = navGroupsAllElements();
      groups.forEach(navGroupEnsureHeadingControls);
      var visibleGroups = groups.filter(function(g) { return !g.hidden && navGroupHasVisibleLinks(g); });
      groups.forEach(function(group) {
        var grip = group.querySelector ? group.querySelector('.oc-nav-group-drag-handle') : null;
        var controls = group.querySelector ? group.querySelector('.oc-nav-group-controls') : null;
        var upBtn = group.querySelector ? group.querySelector('[data-nav-group-move="up"]') : null;
        var downBtn = group.querySelector ? group.querySelector('[data-nav-group-move="down"]') : null;
        if (locked) {
          if (grip) {
            grip.disabled = true;
            grip.hidden = true;
            grip.draggable = false;
            grip.setAttribute('aria-disabled', 'true');
          }
          if (controls) controls.hidden = true;
          if (upBtn) {
            upBtn.disabled = true;
            upBtn.setAttribute('aria-disabled', 'true');
          }
          if (downBtn) {
            downBtn.disabled = true;
            downBtn.setAttribute('aria-disabled', 'true');
          }
          return;
        }
        var visIdx = visibleGroups.indexOf(group);
        var disableUp = visIdx <= 0;
        var disableDown = visIdx < 0 || visIdx >= visibleGroups.length - 1;
        if (grip) {
          grip.disabled = false;
          grip.hidden = false;
          grip.draggable = true;
          grip.removeAttribute('aria-disabled');
        }
        if (controls) controls.hidden = false;
        if (upBtn) {
          upBtn.disabled = disableUp;
          if (disableUp) upBtn.setAttribute('aria-disabled', 'true');
          else upBtn.removeAttribute('aria-disabled');
        }
        if (downBtn) {
          downBtn.disabled = disableDown;
          if (disableDown) downBtn.setAttribute('aria-disabled', 'true');
          else downBtn.removeAttribute('aria-disabled');
        }
      });
    }

    function navGroupsSyncLock() {
      if (navGroupsIsLocked()) {
        navGroupsKeyboardEnd();
        navGroupsDragClear();
      }
      navGroupsSyncControls();
    }

    // Run fn with the mutation observer muted, so DOM changes made by this
    // module do not schedule another refresh.
    function navGroupsQuiet(fn) {
      var was = _navGroupsRefreshing;
      _navGroupsRefreshing = true;
      try {
        fn();
      } finally {
        if (_navGroupsObserver && typeof _navGroupsObserver.takeRecords === 'function') {
          _navGroupsObserver.takeRecords();
        }
        _navGroupsRefreshing = was;
      }
    }

    function navGroupsRefresh() {
      if (_navGroupsRefreshing) return;
      if (navGroupsIsLocked()) navGroupsKeyboardEnd();
      navGroupsQuiet(function() {
        navGroupsSyncVisibility();
        navGroupsApplyOrder(navGroupsReadOrder());
        navGroupsSyncControls();
        navGroupsApplyCollapsed(navGroupsReadCollapsed());
      });
    }

    // ── Layout snapshot hooks (js/layout.js) ──
    function navGroupsSnapshotOrder() {
      return navGroupsReadOrder().slice();
    }

    function navGroupsSnapshotCollapsed() {
      return navGroupsReadCollapsed();
    }

    // Apply a saved arrangement: a missing order means the default order and
    // a missing collapsed map means every group expanded.
    function navGroupsApplySnapshot(order, collapsed) {
      navGroupsKeyboardEnd();
      navGroupsQuiet(function() {
        navGroupsWriteOrder(Array.isArray(order) ? order : null);
        navGroupsWriteCollapsed(collapsed || {});
      });
      navGroupsRefresh();
    }

    // Move groupId one visible position in direction ('up' | 'down'), skipping
    // hidden groups so hidden groups keep their saved positions. Returns the
    // new order array, or null if the move cannot apply.
    function navGroupsMoveInOrder(order, groupId, direction, isVisibleFn) {
      if (direction !== 'up' && direction !== 'down') return null;
      var list = Array.isArray(order) ? order.slice() : navGroupsDefaultOrder();
      var idx = list.indexOf(groupId);
      if (idx < 0) return null;
      var check = typeof isVisibleFn === 'function' ? isVisibleFn : function() { return true; };
      if (!check(groupId)) return null;
      var step = direction === 'up' ? -1 : 1;
      var targetId = null;
      for (var i = idx + step; i >= 0 && i < list.length; i += step) {
        if (check(list[i])) {
          targetId = list[i];
          break;
        }
      }
      if (!targetId) return null;
      list.splice(idx, 1);
      var targetIdx = list.indexOf(targetId);
      list.splice(direction === 'up' ? targetIdx : targetIdx + 1, 0, groupId);
      return list;
    }

    function navGroupsAnnounce(msg) {
      if (typeof dashboardLayoutAnnounce === 'function') {
        dashboardLayoutAnnounce(msg);
        return;
      }
      if (typeof document === 'undefined') return;
      var live = document.getElementById('dashboard-layout-live');
      if (live) live.textContent = msg;
    }

    function navGroupsPositionText(groupId, order) {
      var el = typeof document !== 'undefined' ? document.getElementById(groupId) : null;
      var visibleIds = (order || navGroupsCurrentDomOrder()).filter(function(id) { return navGroupIsVisible(id); });
      var pos = visibleIds.indexOf(groupId) + 1;
      if (pos <= 0) return navGroupLabelText(el) + ' group';
      return navGroupLabelText(el) + ' group, position ' + pos + ' of ' + visibleIds.length;
    }

    function navGroupsFocus(groupId, button, fallbackDirection) {
      var el = typeof document !== 'undefined' ? document.getElementById(groupId) : null;
      if (!el || !el.querySelector) return;
      var btn = button || (fallbackDirection ? el.querySelector('[data-nav-group-move="' + fallbackDirection + '"]') : null);
      var target = (btn && !btn.disabled && !btn.hidden) ? btn : el.querySelector('.oc-nav-group-drag-handle');
      if (target && !target.disabled && !target.hidden && typeof target.focus === 'function') {
        target.focus({ preventScroll: true });
      }
    }

    // Apply, save and re-sync a new group order. _navGroupsMoving lets the
    // grip's focusout ignore the blur a browser may fire while the focused
    // heading is re-inserted.
    function navGroupsCommitOrder(next) {
      _navGroupsMoving = true;
      try {
        navGroupsQuiet(function() {
          navGroupsApplyOrder(next);
          navGroupsWriteOrder(next);
          navGroupsSyncControls();
        });
      } finally {
        _navGroupsMoving = false;
      }
    }

    function navGroupsMove(groupId, direction, opts) {
      if (navGroupsIsLocked()) return false;
      if (direction !== 'up' && direction !== 'down') return false;
      navGroupsSyncVisibility();
      var currentOrder = navGroupsNormalizeOrder(
        navGroupsCurrentDomOrder().length ? navGroupsCurrentDomOrder() : navGroupsReadOrder()
      );
      var isVisible = function(id) { return navGroupIsVisible(id); };
      var next = navGroupsMoveInOrder(currentOrder, groupId, direction, isVisible);
      if (!next) return false;
      navGroupsCommitOrder(next);
      if (next.filter(isVisible).indexOf(groupId) >= 0) {
        navGroupsAnnounce(navGroupsPositionText(groupId, next) + '.');
      }
      if (opts && opts.restoreFocus) navGroupsFocus(groupId, opts.button, direction);
      return true;
    }

    // Place groupId directly before (or after) targetId. Pure: returns the new
    // order, or null when the drop cannot apply. Hidden groups keep their
    // slots because only the dragged id moves.
    function navGroupsDropInOrder(order, groupId, targetId, after) {
      var list = Array.isArray(order) ? order.slice() : navGroupsDefaultOrder();
      if (!groupId || !targetId || groupId === targetId) return null;
      if (list.indexOf(groupId) < 0 || list.indexOf(targetId) < 0) return null;
      list.splice(list.indexOf(groupId), 1);
      var idx = list.indexOf(targetId);
      list.splice(after ? idx + 1 : idx, 0, groupId);
      return list;
    }

    // Drop a dragged group next to a target group. Returns true when the
    // order changed.
    function navGroupsDrop(groupId, targetId, after, opts) {
      if (navGroupsIsLocked()) return false;
      navGroupsSyncVisibility();
      if (!navGroupIsVisible(groupId) || !navGroupIsVisible(targetId)) return false;
      var current = navGroupsNormalizeOrder(navGroupsCurrentDomOrder());
      var next = navGroupsDropInOrder(current, groupId, targetId, after);
      if (!next || navGroupsOrdersEqual(next, current, current)) return false;
      navGroupsCommitOrder(next);
      navGroupsAnnounce('Dropped ' + navGroupsPositionText(groupId, next) + '.');
      if (opts && opts.restoreFocus) navGroupsFocus(groupId, null, null);
      return true;
    }

    // The gap a pointer at clientY points at: before the first visible group
    // whose vertical midpoint is below it, else after the last one. A drop
    // over another group's links therefore lands directly before or after
    // that group, never inside it.
    function navGroupsDropSlot(clientY, draggedId) {
      var groups = navGroupsAllElements().filter(function(g) {
        return g.id !== draggedId && navGroupIsVisible(g);
      });
      if (!groups.length) return null;
      for (var i = 0; i < groups.length; i++) {
        var rect = groups[i].getBoundingClientRect ? groups[i].getBoundingClientRect() : null;
        if (!rect) continue;
        if (clientY < rect.top + rect.height / 2) return { targetId: groups[i].id, after: false };
      }
      return { targetId: groups[groups.length - 1].id, after: true };
    }

    function navGroupsDragClearIndicator() {
      var sidebar = navGroupsSidebarEl();
      if (!sidebar || !sidebar.querySelectorAll) return;
      navGroupsQuiet(function() {
        Array.prototype.forEach.call(sidebar.querySelectorAll('.oc-nav-group-drop-indicator'), function(el) {
          if (el.parentElement) el.parentElement.removeChild(el);
        });
      });
    }

    function navGroupsDragShowIndicator(slot) {
      var sidebar = navGroupsSidebarEl();
      if (!sidebar || !slot) return;
      var target = typeof document !== 'undefined' ? document.getElementById(slot.targetId) : null;
      if (!target || target.parentElement !== sidebar) return;
      navGroupsDragClearIndicator();
      navGroupsQuiet(function() {
        var indicator = document.createElement('div');
        indicator.className = 'oc-nav-group-drop-indicator';
        indicator.setAttribute('aria-hidden', 'true');
        sidebar.insertBefore(indicator, slot.after ? (target.nextElementSibling || null) : target);
      });
    }

    function navGroupsDragClear() {
      var id = _navGroupsDragId;
      _navGroupsDragId = null;
      navGroupsDragClearIndicator();
      if (!id) return;
      var group = typeof document !== 'undefined' ? document.getElementById(id) : null;
      if (group && group.classList) group.classList.remove('oc-nav-group-dragging');
      var grip = group && group.querySelector ? group.querySelector('.oc-nav-group-drag-handle') : null;
      if (grip) grip.setAttribute('aria-pressed', 'false');
    }

    // ── Keyboard pick-up / move / drop / cancel from a heading grip ──
    function navGroupsKeyboardGrip(groupId) {
      var group = typeof document !== 'undefined' ? document.getElementById(groupId) : null;
      return group && group.querySelector ? group.querySelector('.oc-nav-group-drag-handle') : null;
    }

    function navGroupsKeyboardEnd() {
      if (!_navGroupsKeyboard) return;
      var grip = navGroupsKeyboardGrip(_navGroupsKeyboard.id);
      if (grip) grip.setAttribute('aria-pressed', 'false');
      _navGroupsKeyboard = null;
    }

    function navGroupsKeyboardPickUp(groupId) {
      if (navGroupsIsLocked() || !navGroupIsVisible(groupId)) return false;
      navGroupsKeyboardEnd();
      _navGroupsKeyboard = { id: groupId, snapshot: navGroupsNormalizeOrder(navGroupsCurrentDomOrder()) };
      var grip = navGroupsKeyboardGrip(groupId);
      if (grip) grip.setAttribute('aria-pressed', 'true');
      navGroupsAnnounce('Picked up ' + navGroupsPositionText(groupId) + '. Use the up and down arrow keys to move it, Space or Enter to drop, Escape to cancel.');
      return true;
    }

    function navGroupsKeyboardDrop() {
      if (!_navGroupsKeyboard) return false;
      var id = _navGroupsKeyboard.id;
      navGroupsKeyboardEnd();
      navGroupsAnnounce('Dropped ' + navGroupsPositionText(id) + '.');
      return true;
    }

    function navGroupsKeyboardCancel() {
      if (!_navGroupsKeyboard) return false;
      var id = _navGroupsKeyboard.id;
      var snapshot = _navGroupsKeyboard.snapshot;
      navGroupsKeyboardEnd();
      if (!navGroupsOrdersEqual(navGroupsCurrentDomOrder(), snapshot, snapshot)) navGroupsCommitOrder(snapshot);
      navGroupsAnnounce('Move cancelled. ' + navGroupsPositionText(id, snapshot) + '.');
      navGroupsFocus(id, navGroupsKeyboardGrip(id), null);
      return true;
    }

    function navGroupsHandleGripKey(ev) {
      var target = ev && ev.target;
      var grip = target && target.closest ? target.closest('[data-nav-group-grip]') : null;
      if (!grip) return false;
      var gid = grip.getAttribute('data-nav-group-grip');
      var key = ev.key;
      if (navGroupsIsLocked() || grip.disabled) return false;
      var dir = key === 'ArrowUp' ? 'up' : (key === 'ArrowDown' ? 'down' : '');
      var carrying = !!(_navGroupsKeyboard && _navGroupsKeyboard.id === gid);
      if (dir && ev.altKey) {
        ev.preventDefault();
        navGroupsMove(gid, dir, { restoreFocus: true, button: grip });
        return true;
      }
      if (key === ' ' || key === 'Spacebar' || key === 'Enter') {
        ev.preventDefault();
        if (carrying) navGroupsKeyboardDrop();
        else navGroupsKeyboardPickUp(gid);
        return true;
      }
      if (!carrying) return false;
      if (key === 'Escape' || key === 'Esc') {
        ev.preventDefault();
        if (ev.stopPropagation) ev.stopPropagation();
        navGroupsKeyboardCancel();
        return true;
      }
      if (dir) {
        ev.preventDefault();
        navGroupsMove(gid, dir, { restoreFocus: true, button: grip });
        return true;
      }
      return false;
    }

    function _navGroupsMutationNeedsRefresh(mutations) {
      for (var i = 0; i < mutations.length; i++) {
        var m = mutations[i];
        var t = m.target;
        if (!t) continue;
        if (t === document.body && m.attributeName === 'class') return true;
        if (t.classList && (
          t.classList.contains('oc-nav-group-drag-handle') ||
          t.classList.contains('oc-nav-group-move-btn') ||
          t.classList.contains('oc-nav-group-controls') ||
          t.classList.contains('oc-nav-group-title') ||
          t.classList.contains('oc-nav-group-toggle') ||
          t.classList.contains('oc-nav-group-chevron') ||
          t.classList.contains('oc-nav-group-marker') ||
          t.classList.contains('oc-nav-group-drop-indicator')
        )) {
          continue;
        }
        if (t.getAttribute && t.getAttribute('data-nav-group-heading')) continue;
        if (m.type === 'childList') return true;
        if (m.type === 'attributes' && t.classList && t.classList.contains('oc-nav-item')) return true;
        // A count going to or from zero moves a collapsed group's waiting marker.
        if (m.type === 'attributes' && t.classList && t.classList.contains('oc-nav-count')) return true;
      }
      return false;
    }

    function initNavGroups() {
      var sidebar = navGroupsSidebarEl();
      if (!sidebar) return;
      navGroupsRefresh();
      if (sidebar.dataset && sidebar.dataset.navGroupsInit === '1') return;
      if (sidebar.dataset) sidebar.dataset.navGroupsInit = '1';

      if (sidebar.addEventListener) {
        sidebar.addEventListener('click', function(ev) {
          var target = ev.target;
          if (!target || !target.closest) return;
          var grip = target.closest('[data-nav-group-grip]');
          if (grip) {
            ev.preventDefault();
            ev.stopPropagation();
            return;
          }
          var toggle = target.closest('[data-nav-group-toggle]');
          if (toggle) {
            ev.preventDefault();
            ev.stopPropagation();
            navGroupsSetCollapsed(toggle.getAttribute('data-nav-group-toggle'));
            return;
          }
          var moveBtn = target.closest('[data-nav-group-move]');
          if (!moveBtn) return;
          ev.preventDefault();
          ev.stopPropagation();
          if (moveBtn.disabled || navGroupsIsLocked()) return;
          var dir = moveBtn.getAttribute('data-nav-group-move');
          var gid = moveBtn.getAttribute('data-nav-group-id');
          if (gid && dir) navGroupsMove(gid, dir, { restoreFocus: true, button: moveBtn });
        });

        sidebar.addEventListener('keydown', function(ev) {
          if (navGroupsHandleGripKey(ev) && ev.stopPropagation) ev.stopPropagation();
        });

        // Leaving the grip while carrying a group keeps where it is now
        // (every step is already saved), like the section grips do.
        sidebar.addEventListener('focusout', function(ev) {
          if (_navGroupsMoving || !_navGroupsKeyboard) return;
          var grip = ev.target && ev.target.closest ? ev.target.closest('[data-nav-group-grip]') : null;
          if (grip && grip.getAttribute('data-nav-group-grip') === _navGroupsKeyboard.id) navGroupsKeyboardEnd();
        });

        sidebar.addEventListener('dragstart', function(ev) {
          var grip = ev.target && ev.target.closest ? ev.target.closest('[data-nav-group-grip]') : null;
          if (!grip) return;
          var gid = grip.getAttribute('data-nav-group-grip');
          if (navGroupsIsLocked() || grip.disabled || !navGroupIsVisible(gid)) {
            ev.preventDefault();
            return;
          }
          ev.stopPropagation();
          navGroupsKeyboardEnd();
          _navGroupsDragId = gid;
          _navGroupsDragDropped = false;
          var group = document.getElementById(gid);
          if (group && group.classList) group.classList.add('oc-nav-group-dragging');
          grip.setAttribute('aria-pressed', 'true');
          if (ev.dataTransfer) {
            ev.dataTransfer.effectAllowed = 'move';
            try { ev.dataTransfer.setData('text/plain', 'nav-group:' + gid); } catch (e) {}
          }
          navGroupsAnnounce('Moving ' + navGroupsPositionText(gid) + '.');
        });

        sidebar.addEventListener('dragover', function(ev) {
          if (!_navGroupsDragId) return;
          ev.preventDefault();
          if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'move';
          navGroupsDragShowIndicator(navGroupsDropSlot(ev.clientY, _navGroupsDragId));
        });

        sidebar.addEventListener('drop', function(ev) {
          if (!_navGroupsDragId) return;
          ev.preventDefault();
          ev.stopPropagation();
          var gid = _navGroupsDragId;
          var slot = navGroupsDropSlot(ev.clientY, gid);
          navGroupsDragClear();
          _navGroupsDragDropped = true;
          if (!slot || !navGroupsDrop(gid, slot.targetId, slot.after, { restoreFocus: true })) {
            navGroupsAnnounce('Move cancelled. ' + navGroupsPositionText(gid) + '.');
          }
        });

        sidebar.addEventListener('dragend', function() {
          if (!_navGroupsDragId) return;
          var gid = _navGroupsDragId;
          navGroupsDragClear();
          if (!_navGroupsDragDropped) navGroupsAnnounce('Move cancelled. ' + navGroupsPositionText(gid) + '.');
          _navGroupsDragDropped = false;
        });
      }

      if (typeof MutationObserver === 'function' && !_navGroupsObserver) {
        _navGroupsObserver = new MutationObserver(function(mutations) {
          if (_navGroupsRefreshing) return;
          if (_navGroupsMutationNeedsRefresh(mutations)) navGroupsRefresh();
        });
        _navGroupsObserver.observe(sidebar, {
          childList: true,
          subtree: true,
          attributes: true,
          attributeFilter: ['hidden', 'style', 'class', 'data-zero']
        });
        if (document.body) {
          _navGroupsObserver.observe(document.body, {
            attributes: true,
            attributeFilter: ['class']
          });
        }
      }
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initNavGroups);
      } else {
        // The main script is deferred, so readyState is 'interactive' here.
        // Defer to a microtask so every top-level declaration in the rest of
        // the concatenated script is initialized before this runs (TDZ guard).
        queueMicrotask(initNavGroups);
      }
    }
