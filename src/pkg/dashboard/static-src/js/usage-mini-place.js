    // Where the mini usage gauges sit and whether they are folded into the slim
    // tab on the right edge (hivecommons/hive#28602). The viewer's choice lives
    // here and in this browser's storage, never in the markup renderUsageMini
    // rebuilds, so a data refresh cannot move the block or unfold it.
    const USAGE_MINI_PREFS_KEY = 'hive.dashboard.usageMini';
    const USAGE_MINI_PREFS_VERSION = 1;
    // A press that moves less than this is a click, not a drag.
    const USAGE_MINI_DRAG_THRESHOLD_PX = 5;
    const USAGE_MINI_EDGE_PX = 4;
    const USAGE_MINI_KEY_STEP_PX = 16;
    // A refresh held back by a press is drawn this long after the release, so
    // the gauge that was pressed is still there when its click arrives.
    const USAGE_MINI_RENDER_AFTER_PRESS_MS = 100;
    const USAGE_MINI_ARROWS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
    const USAGE_MINI_COLLAPSE_LABEL = 'Collapse plan usage into a tab on the right edge';
    const USAGE_MINI_EXPAND_LABEL = 'Show plan usage';
    const USAGE_MINI_HANDLE_TITLE = 'Drag to move, or use the arrow keys. Double-click or press Enter to put it back in the corner.';
    const USAGE_MINI_HANDLE_LABEL = 'Move plan usage. Arrow keys move it, Enter puts it back in the corner.';

    let _usageMiniPrefs = null;
    let _usageMiniPress = null;
    let _usageMiniRenderHeld = false;
    let _usageMiniDropClick = false;
    let _usageMiniBoundHost = null;

    // x and y are the wanted top left corner, or null for the default corner.
    function usageMiniPrefs() {
      if (_usageMiniPrefs) return _usageMiniPrefs;
      const read = typeof hivePrefs !== 'undefined' ? hivePrefs.get(USAGE_MINI_PREFS_KEY, null) : null;
      const saved = read && read.v === USAGE_MINI_PREFS_VERSION ? read : {};
      const placed = Number.isFinite(saved.x) && Number.isFinite(saved.y);
      _usageMiniPrefs = { v: USAGE_MINI_PREFS_VERSION, collapsed: saved.collapsed === true, x: placed ? saved.x : null, y: placed ? saved.y : null };
      return _usageMiniPrefs;
    }

    function usageMiniSavePrefs() {
      if (typeof hivePrefs !== 'undefined') hivePrefs.set(USAGE_MINI_PREFS_KEY, usageMiniPrefs());
    }

    function usageMiniCollapsed() { return usageMiniPrefs().collapsed; }

    function usageMiniIsDrag(dx, dy) { return Math.hypot(dx, dy) >= USAGE_MINI_DRAG_THRESHOLD_PX; }

    // usageMiniClamp keeps a box of the given size whole inside the area; one
    // too big for the area keeps its top left corner in view.
    function usageMiniClamp(pos, size, area) {
      return {
        x: Math.round(Math.max(area.left, Math.min(area.right - size.width, pos.x))),
        y: Math.round(Math.max(area.top, Math.min(area.bottom - size.height, pos.y))),
      };
    }

    // The window below the navbar, which is drawn above the block and would hide it.
    function usageMiniArea() {
      const root = document.documentElement;
      return {
        left: USAGE_MINI_EDGE_PX,
        top: usageMiniNavbarBottom() + USAGE_MINI_EDGE_PX,
        right: (root.clientWidth || window.innerWidth) - USAGE_MINI_EDGE_PX,
        bottom: (root.clientHeight || window.innerHeight) - USAGE_MINI_EDGE_PX,
      };
    }

    // usageMiniApplyPlace puts the block where the prefs say. The saved position
    // is left alone when the window is too small for it, so it comes back when
    // the window grows again.
    function usageMiniApplyPlace(host) {
      const prefs = usageMiniPrefs();
      host.classList.toggle('usage-mini--collapsed', prefs.collapsed);
      const placed = !prefs.collapsed && prefs.x !== null;
      host.classList.toggle('usage-mini--placed', placed);
      let tipLeft = false;
      let tipUp = false;
      if (placed) {
        const size = { width: host.offsetWidth, height: host.offsetHeight };
        const area = usageMiniArea();
        const at = usageMiniClamp(prefs, size, area);
        host.style.setProperty('--usage-mini-x', at.x + 'px');
        host.style.setProperty('--usage-mini-y', at.y + 'px');
        // The tooltip opens towards the middle of the window.
        tipLeft = at.x + size.width / 2 < (area.left + area.right) / 2;
        tipUp = at.y + size.height / 2 > (area.top + area.bottom) / 2;
      }
      host.classList.toggle('usage-mini--tip-left', tipLeft);
      host.classList.toggle('usage-mini--tip-up', tipUp);
    }

    function usageMiniMoveTo(host, pos) {
      const at = usageMiniClamp(pos, { width: host.offsetWidth, height: host.offsetHeight }, usageMiniArea());
      const prefs = usageMiniPrefs();
      prefs.x = at.x;
      prefs.y = at.y;
      usageMiniApplyPlace(host);
    }

    function usageMiniResetPlace(host) {
      const prefs = usageMiniPrefs();
      prefs.x = null;
      prefs.y = null;
      usageMiniSavePrefs();
      usageMiniApplyPlace(host);
    }

    // usageMiniSyncToggle keeps the button and the tab's dot in step with the
    // state; the provider with the least left decides the dot's colour.
    function usageMiniSyncToggle(host, items) {
      const btn = document.getElementById('usage-mini-toggle');
      if (!btn) return;
      if (items) {
        const least = items.reduce((low, item) => (!low || item.left < low.left ? item : low), null);
        host.dataset.status = least ? least.status : '';
        host.dataset.least = least ? least.name + ' ' + least.left + '% remaining' : '';
      }
      const collapsed = usageMiniCollapsed();
      const label = collapsed ? USAGE_MINI_EXPAND_LABEL + (host.dataset.least ? ' (' + host.dataset.least + ')' : '') : USAGE_MINI_COLLAPSE_LABEL;
      btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      btn.setAttribute('aria-label', label);
      btn.title = label;
    }

    function usageMiniToggleCollapsed(host) {
      const prefs = usageMiniPrefs();
      prefs.collapsed = !prefs.collapsed;
      usageMiniSavePrefs();
      usageMiniStopFlight(host);
      usageMiniApplyPlace(host);
      usageMiniSyncToggle(host, null);
    }

    // usageMiniHoldRender answers true while the block is pressed or dragged:
    // the refresh then waits for the release.
    function usageMiniHoldRender() {
      if (!_usageMiniPress) return false;
      _usageMiniRenderHeld = true;
      return true;
    }

    function usageMiniPressStart(event) {
      const host = event.currentTarget;
      _usageMiniDropClick = false;
      if (_usageMiniPress || event.button !== 0 || event.isPrimary === false || usageMiniCollapsed()) return;
      _usageMiniPress = { host: host, id: event.pointerId, startX: event.clientX, startY: event.clientY, left: 0, top: 0, dragging: false };
      window.addEventListener('pointermove', usageMiniPressMove);
      window.addEventListener('pointerup', usageMiniPressEnd);
      window.addEventListener('pointercancel', usageMiniPressEnd);
    }

    function usageMiniPressMove(event) {
      const press = _usageMiniPress;
      if (!press || event.pointerId !== press.id) return;
      // The button was let go where the page could not see it.
      if (event.buttons === 0) { usageMiniPressEnd(event); return; }
      const dx = event.clientX - press.startX;
      const dy = event.clientY - press.startY;
      if (!press.dragging) {
        if (!usageMiniIsDrag(dx, dy)) return;
        usageMiniStopFlight(press.host);
        const box = press.host.getBoundingClientRect();
        press.left = box.left;
        press.top = box.top;
        press.dragging = true;
        press.host.classList.toggle('usage-mini--dragging', true);
        // Only now: capturing on the press would take the click from the gauge.
        try { press.host.setPointerCapture(press.id); } catch (e) { /* the pointer is already gone */ }
      }
      usageMiniMoveTo(press.host, { x: press.left + dx, y: press.top + dy });
    }

    function usageMiniPressEnd(event) {
      const press = _usageMiniPress;
      if (!press || event.pointerId !== press.id) return;
      _usageMiniPress = null;
      window.removeEventListener('pointermove', usageMiniPressMove);
      window.removeEventListener('pointerup', usageMiniPressEnd);
      window.removeEventListener('pointercancel', usageMiniPressEnd);
      if (press.dragging) {
        press.host.classList.toggle('usage-mini--dragging', false);
        _usageMiniDropClick = true;
        usageMiniSavePrefs();
      }
      if (_usageMiniRenderHeld) {
        _usageMiniRenderHeld = false;
        setTimeout(renderUsageMini, USAGE_MINI_RENDER_AFTER_PRESS_MS);
      }
    }

    // The click a browser sends at the end of a drag is not a click on a gauge.
    // A click from the keyboard (detail 0) always counts.
    function usageMiniClickCapture(event) {
      if (!_usageMiniDropClick || event.detail === 0) return;
      _usageMiniDropClick = false;
      event.preventDefault();
      event.stopPropagation();
    }

    function usageMiniHandleKey(event) {
      const step = USAGE_MINI_ARROWS[event.key];
      if (!step || event.altKey || event.ctrlKey || event.metaKey) return;
      event.preventDefault();
      event.stopPropagation();
      const host = _usageMiniBoundHost;
      const box = host.getBoundingClientRect();
      usageMiniMoveTo(host, { x: box.left + step[0] * USAGE_MINI_KEY_STEP_PX, y: box.top + step[1] * USAGE_MINI_KEY_STEP_PX });
      usageMiniSavePrefs();
    }

    function usageMiniBind(host) {
      if (_usageMiniBoundHost === host) return;
      _usageMiniBoundHost = host;
      host.addEventListener('pointerdown', usageMiniPressStart);
      host.addEventListener('click', usageMiniClickCapture, true);
      const toggle = document.getElementById('usage-mini-toggle');
      if (toggle) toggle.addEventListener('click', () => usageMiniToggleCollapsed(host));
      const handle = document.getElementById('usage-mini-handle');
      if (!handle) return;
      handle.addEventListener('keydown', usageMiniHandleKey);
      // Double-click, or Enter/Space (detail 0), puts the block back.
      handle.addEventListener('click', (event) => { if (event.detail !== 1) usageMiniResetPlace(host); });
    }

    // The drag handle, the gauges container and the collapse tab are mounted
    // here instead of shipping in the page: the served shell has a 1 MiB
    // budget (hivecommons/hive#23619), the block stays hidden until its first
    // render anyway, and their labels then travel in this externalized script
    // rather than in the shell. renderUsageMini calls this before it looks
    // for #usage-mini-gauges; a page that already carries the controls (a
    // test fixture) is left alone.
    function usageMiniMount() {
      const host = document.getElementById('usage-mini');
      if (!host || document.getElementById('usage-mini-gauges')) return;
      const handle = document.createElement('button');
      handle.type = 'button';
      handle.id = 'usage-mini-handle';
      handle.className = 'usage-mini__handle';
      handle.title = USAGE_MINI_HANDLE_TITLE;
      handle.setAttribute('aria-label', USAGE_MINI_HANDLE_LABEL);
      const grip = document.createElement('span');
      grip.setAttribute('aria-hidden', 'true');
      grip.textContent = '⠿';
      handle.appendChild(grip);
      const gauges = document.createElement('div');
      gauges.id = 'usage-mini-gauges';
      gauges.className = 'usage-mini__gauges';
      const toggle = document.createElement('button');
      toggle.type = 'button';
      toggle.id = 'usage-mini-toggle';
      toggle.className = 'usage-mini__toggle';
      toggle.setAttribute('aria-expanded', usageMiniCollapsed() ? 'false' : 'true');
      toggle.setAttribute('aria-controls', 'usage-mini-gauges');
      toggle.setAttribute('aria-label', USAGE_MINI_COLLAPSE_LABEL);
      const chevron = document.createElement('span');
      chevron.className = 'usage-mini__chevron';
      chevron.setAttribute('aria-hidden', 'true');
      chevron.textContent = '›';
      toggle.appendChild(chevron);
      const dot = document.createElement('span');
      dot.className = 'usage-mini__dot';
      dot.setAttribute('aria-hidden', 'true');
      toggle.appendChild(dot);
      host.appendChild(handle);
      host.appendChild(gauges);
      host.appendChild(toggle);
    }

