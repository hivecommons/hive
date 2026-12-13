    // ── Sidebar top-level nav groups: order rules and heading move controls ──
    // Keyed by stable .oc-nav-group ids (#23546). Persisted in localStorage
    // (never in display mode); hidden groups keep their saved position and are
    // skipped by move controls. When body.dashboard-layout-locked is set, the
    // heading grip and move buttons are unavailable and no move happens.
    var NAV_GROUPS_ORDER_KEY = 'hive.dashboard.navGroupsOrder';
    var NAV_GROUPS_ORDER_VERSION = 1;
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
    var _navGroupsObserver = null;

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

    function navGroupItemVisible(item) {
      if (!item) return false;
      if (item.hidden || (item.hasAttribute && item.hasAttribute('hidden'))) return false;
      if (item.style && item.style.display === 'none') return false;
      if (item.classList && (
        item.classList.contains('xp-nav-hidden') ||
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
      if (label.getAttribute('data-nav-group-heading') === group.id && hasGrip && hasUp && hasDown) return;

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
      grip.title = 'Move ' + labelText + ' group';
      grip.textContent = '⠿';

      var titleSpan = document.createElement('span');
      titleSpan.className = 'oc-nav-group-title';
      titleSpan.textContent = labelText;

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
      label.appendChild(titleSpan);
      label.appendChild(controls);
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
      navGroupsSyncControls();
    }

    function navGroupsRefresh() {
      if (_navGroupsRefreshing) return;
      _navGroupsRefreshing = true;
      try {
        navGroupsSyncVisibility();
        navGroupsApplyOrder(navGroupsReadOrder());
        navGroupsSyncControls();
      } finally {
        if (_navGroupsObserver && typeof _navGroupsObserver.takeRecords === 'function') {
          _navGroupsObserver.takeRecords();
        }
        _navGroupsRefreshing = false;
      }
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
      _navGroupsRefreshing = true;
      try {
        navGroupsApplyOrder(next);
        navGroupsWriteOrder(next);
        navGroupsSyncControls();
      } finally {
        if (_navGroupsObserver && typeof _navGroupsObserver.takeRecords === 'function') {
          _navGroupsObserver.takeRecords();
        }
        _navGroupsRefreshing = false;
      }
      var el = typeof document !== 'undefined' ? document.getElementById(groupId) : null;
      var visibleIds = next.filter(isVisible);
      var pos = visibleIds.indexOf(groupId) + 1;
      if (pos > 0) {
        navGroupsAnnounce(navGroupLabelText(el) + ' group, position ' + pos + ' of ' + visibleIds.length + '.');
      }
      if (opts && opts.restoreFocus && el && el.querySelector) {
        var btn = opts.button || el.querySelector('[data-nav-group-move="' + direction + '"]');
        var target = (btn && !btn.disabled && !btn.hidden) ? btn : el.querySelector('.oc-nav-group-drag-handle');
        if (target && !target.disabled && !target.hidden && typeof target.focus === 'function') {
          target.focus();
        }
      }
      return true;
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
          t.classList.contains('oc-nav-group-title')
        )) {
          continue;
        }
        if (t.getAttribute && t.getAttribute('data-nav-group-heading')) continue;
        if (m.type === 'childList') return true;
        if (m.type === 'attributes' && t.classList && t.classList.contains('oc-nav-item')) return true;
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
          var moveBtn = target.closest('[data-nav-group-move]');
          if (!moveBtn) return;
          ev.preventDefault();
          ev.stopPropagation();
          if (moveBtn.disabled || navGroupsIsLocked()) return;
          var dir = moveBtn.getAttribute('data-nav-group-move');
          var gid = moveBtn.getAttribute('data-nav-group-id');
          if (gid && dir) navGroupsMove(gid, dir, { restoreFocus: true, button: moveBtn });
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
          attributeFilter: ['hidden', 'style', 'class']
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
        initNavGroups();
      }
    }
