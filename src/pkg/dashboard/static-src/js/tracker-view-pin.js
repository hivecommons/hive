    // ── Activity Monitor view pin ───────────────────────────────────────
    // The rows a viewer is reading stay where they are on screen while the
    // dashboard updates around them (hivecommons/hive#27006).
    //
    // Measured on a live hive and on a replay of its payloads, the list
    // moved under the viewer for four reasons the older anchors could not
    // see:
    //   - the scroll stabilizer only reacts to a section RESIZE, so rows
    //     re-ordered above the viewport (same total height) were never
    //     corrected, and a row collapsing out over 300ms was corrected a
    //     frame late on every frame;
    //   - its anchor was the first row with any pixel below y=0, a row that
    //     sits under the sticky bars; when that row left the payload the
    //     anchor fell back to the section's top edge and the correction
    //     threw the list by the height of everything that changed above;
    //   - native scroll anchoring corrected the same shift a second time
    //     whenever the browser's own anchor node survived the reconcile,
    //     and not at all when the node was swapped;
    //   - every one of those corrections is a window scroll, and the row
    //     menu closes on any window scroll.
    //
    // This keeps ONE owner of the scroll position while a tracker row is on
    // screen. It remembers where a short list of rows sits (the row under
    // the pointer, focus or open menu first, then the visible rows from the
    // middle of the view outward, then their nearest neighbours), and after anything changes it
    // puts the first of them that still exists back at the same viewport
    // offset. Positions are compared net of the viewer's own scrolling, so
    // wheel, touch momentum and keyboard scrolling are never fought: a row's
    // target moves with every pixel the window scrolled since the capture.
    // Native scroll anchoring is turned off for the section in CSS
    // (overflow-anchor: none) so the two never double-count.
    //
    // Only the row with its open menu is HELD — followed wherever a refresh
    // puts it, so the menu stays on its row. A row the viewer pressed,
    // focused or left the pointer on is preferred but never held: the
    // refresh that answers their own row action re-sorts that row (a decided
    // row moves to another stage column, a held one to another attention
    // tier), and chasing it dragged the page thousands of pixels away from
    // where the reader was (hivecommons/hive#27307).
    const HAM_VIEW_PIN_MIN_DELTA_PX = 0.5;
    // Neighbours kept on each side of the visible rows: the rows that take
    // over as the anchor when every visible row has left the page.
    const HAM_VIEW_PIN_NEIGHBOURS = 6;
    // How long corrections keep running on every frame after the last
    // change. A departing row is held 600ms and collapses for 300ms, an
    // arriving one grows for 220ms; each phase starts with a DOM change that
    // restarts this window, so it only has to outlast the longest one.
    const HAM_VIEW_PIN_FOLLOW_MS = 1200;
    // A row the viewer pressed stays the preferred anchor this long: its
    // action's confirm dialog takes the focus and the pointer elsewhere, and
    // the refresh that shows the result lands a few seconds later. Preferred
    // only, never held: that refresh re-sorts the pressed row, and the view
    // does not chase it (hivecommons/hive#27307).
    const HAM_VIEW_PIN_TOUCHED_MS = 15000;
    let _hamViewPin = null;
    let _hamViewPinTouched = { key: '', at: 0 };
    let _hamViewPinSelfScrollAt = 0;
    let _hamViewPinFollowUntil = 0;
    let _hamViewPinFollowing = false;
    let _hamViewPinLookQueued = false;
    let _hamViewPinObserver = null;
    // The pin whose rows all left the list at once (boxed list only).
    let _hamViewPinLost = null;
    // What the pin's own corrections wrote, as { t, top, at }: a scroll event
    // that lands on one of them is the pin's, everything else is the
    // reader's or the browser's. A time window used to decide this, and a
    // reader's scrollbar drag that began right after a correction landed
    // inside it: the drag was taken for the pin's own scroll, the pin was
    // not measured afresh, and the next correction frame put the reader back
    // where they had been (hivecommons/hive#27798).
    let _hamViewPinSelfScrolls = [];
    const HAM_VIEW_PIN_SELF_SCROLL_KEEP_MS = 500;
    function hamViewPinNoteSelfScroll(t, top) {
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      _hamViewPinSelfScrolls.push({ t: t, top: top, at: now });
      if (_hamViewPinSelfScrolls.length > 16) _hamViewPinSelfScrolls.splice(0, _hamViewPinSelfScrolls.length - 16);
    }
    function hamViewPinOwnScroll(t, top) {
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      _hamViewPinSelfScrolls = _hamViewPinSelfScrolls.filter(function(s) { return now - s.at < HAM_VIEW_PIN_SELF_SCROLL_KEEP_MS; });
      for (let i = 0; i < _hamViewPinSelfScrolls.length; i++) {
        if (_hamViewPinSelfScrolls[i].t === t && Math.abs(_hamViewPinSelfScrolls[i].top - top) < HAM_VIEW_PIN_MIN_DELTA_PX) return true;
      }
      return false;
    }

    // Pure: the anchor candidates, best first. rows is the panel's keyed
    // rows in document order as { key, top, bottom, leaving }; a row is
    // visible when any of it shows between the sticky chrome (viewTop) and
    // the bottom of the viewport (viewBottom). A row that is collapsing out
    // is never an anchor: its own height is what is changing. Returns [] when
    // no row is visible, which hands the scroll back to the section anchors.
    // preferKey leads the list; heldKey (independent of it) marks the one
    // row that is followed wherever a refresh puts it.
    function hamViewPinPick(rows, viewTop, viewBottom, preferKey, neighbours, heldKey) {
      const live = (rows || []).filter(r => r && r.key && !r.leaving && r.bottom > r.top);
      const visible = live.filter(r => r.bottom > viewTop && r.top < viewBottom);
      if (!visible.length) return [];
      const n = Number(neighbours) >= 0 ? Number(neighbours) : 0;
      // A row cut by the sticky chrome is still a better anchor than none,
      // but a fully shown row below it is what the viewer is reading.
      // Of those, the row nearest the middle of the view leads: it is the
      // one the reader's eyes are on, and rows arriving anywhere above it
      // (between it and the head of the screen too) then leave it where it
      // is. With the head row leading, rows that arrived under the head row
      // pushed the middle of the screen down by their height (measured: 45
      // to 541px after a reconnect, hivecommons/hive#27640). Rows equally
      // near keep their order on the page.
      const mid = (viewTop + viewBottom) / 2;
      const away = r => (r.top <= mid && r.bottom >= mid ? 0 : Math.min(Math.abs(r.top - mid), Math.abs(r.bottom - mid)));
      const whole = visible.filter(r => r.top >= viewTop).map((r, i) => ({ r, i, d: away(r) })).sort((a, b) => (a.d - b.d) || (a.i - b.i)).map(x => x.r);
      const cut = visible.filter(r => r.top < viewTop);
      const below = live.filter(r => r.top >= viewBottom).slice(0, n);
      const above = live.filter(r => r.bottom <= viewTop).slice(-n).reverse();
      const order = whole.concat(cut, below, above);
      const prefer = preferKey ? visible.find(r => r.key === preferKey) : null;
      const out = [], seen = {};
      for (const r of (prefer ? [prefer] : []).concat(order)) {
        if (seen[r.key]) continue;
        seen[r.key] = true;
        out.push({ key: r.key, top: r.top, held: r.key === heldKey });
      }
      return out;
    }

    // Pure: how far the view has to scroll to put the first surviving
    // candidate back at its target. topOf(key) is the row's viewport top now,
    // or null when it is gone or collapsing out; scrolled is how far the
    // window has scrolled since the capture, which moves the target with it.
    // null when no candidate survives (nothing to anchor to: leave the
    // scroll position alone).
    // A data refresh can re-sort the list (a row was acted on and sorted to
    // the top, a sort key changed): following a row that changed order
    // against its neighbours would drag the whole view after it, so such a
    // row is skipped for the candidate that stayed in place.
    // That includes the row the viewer pressed, focused or left the pointer
    // on: a row action changes the row's state, the refresh that follows the
    // result toast re-sorts it (often to the head of the list), and following
    // it there threw the reader thousands of pixels away from where they
    // were (hivecommons/hive#27307). Only the row an open row menu hangs on
    // (held) is followed wherever the refresh put it, so the menu stays on
    // its row. A row that only grew or shrank did not change order and is
    // still followed.
    // Rows whose positions changed by the same amount, to within this many
    // pixels, moved together (layout rounds each row to a fraction of one).
    // arrivedAbove(hitTop), when given, is true when a row that was not
    // drawn at the capture is on screen above the anchor now: new content
    // arrived, and the anchor is held for it as before.
    const HAM_VIEW_PIN_TOGETHER_PX = 2;
    function hamViewPinDelta(cands, topOf, scrolled, view, arrivedAbove) {
      const live = [];
      for (const c of (cands || [])) {
        const top = topOf(c.key);
        if (top != null) live.push({ c, top });
      }
      if (!live.length) return null;
      // A row that was re-sorted crossed every candidate between its old
      // place and its new one, and each of those changed order against it
      // alone. So the candidate that changed order against the most others
      // is set aside (the later one on a tie), again and again until the
      // ones left are all in the order they were captured in: those stayed,
      // and the first of them is the anchor. Every surviving candidate is
      // compared, the neighbours beyond the viewport included: a pressed row
      // re-sorted further down the page crosses none of the visible rows
      // above it, and one that moved two places changed order against only
      // two rows, so a count over the first five candidates took neither for
      // re-sorted and the view followed it (hivecommons/hive#27342).
      let stayed = live;
      if (!live[0].c.held) {
        stayed = live.slice();
        for (;;) {
          let worst = -1, most = 0;
          for (let i = 0; i < stayed.length; i++) {
            const a = stayed[i];
            const n = stayed.filter(b => b !== a && (a.top < b.top) !== (a.c.top < b.c.top)).length;
            if (n > 0 && n >= most) { most = n; worst = i; }
          }
          if (worst < 0) break;
          stayed.splice(worst, 1);
        }
      }
      const off = Number(scrolled) || 0;
      // How far a row is from where it was, the viewer's own scrolling netted out.
      const shift = a => a.top - (a.c.top - off);
      let hit = stayed[0];
      const lo = view && Number.isFinite(view.top) ? view.top : -Infinity;
      const hi = view && Number.isFinite(view.bottom) ? view.bottom : Infinity;
      const shown = stayed.filter(a => a.c.top - off >= lo && a.c.top - off < hi);
      // A re-sort alone is not a reason to scroll. When rows sort from the
      // screen to above its first rows, those first rows stayed in order and
      // are pushed down by what landed above them: holding them scrolls the
      // page by that much and moves everything below, which had not moved.
      // Measured on a replay of a live hive with nobody touching the page:
      // three rows sorted above the two at the head of the screen, the six
      // rows under them stood still, and the page scrolled 261px down to
      // hold the two (463px up before #27307, which followed one of the
      // three). So after a re-sort, when more of the rows on screen have not
      // moved at all than would be held by following the anchor, the page is
      // left where it is and the first of those rows becomes the anchor
      // (hivecommons/hive#27337). view is the part of the viewport the list
      // shows in ({ top, bottom }); without it every candidate counts.
      if (stayed.length < live.length && Math.abs(shift(hit)) > HAM_VIEW_PIN_TOGETHER_PX) {
        const still = shown.filter(a => Math.abs(shift(a)) <= HAM_VIEW_PIN_TOGETHER_PX);
        const held = shown.filter(a => Math.abs(shift(a) - shift(hit)) <= HAM_VIEW_PIN_TOGETHER_PX);
        if (still.length > held.length) hit = still[0];
      }
      // A row the viewer is on — the one an open menu hangs on, or the one
      // they pressed, focused or left the pointer on — keeps its place
      // through every update, whatever moved above it: the anchor is held
      // for it as before (the pressed row, #27307's tests; the menu row).
      // Beyond those, a change BETWEEN the top of the view and the anchor
      // row is on the screen: the reader watched the row above gain or lose
      // a line, and what moved below it is that change, honestly. Scrolling
      // the box to undo it moves every row above the change — a second move
      // nothing on the page asked for, the measured "updates move the
      // Activity Monitor" (hivecommons/hive#27798). So when a row on screen
      // above the anchor stayed exactly where it was, the change is below
      // that row and on screen: the list is left alone and that row becomes
      // the anchor. New rows arriving on screen above it still hold the
      // anchor (arrivedAbove, #27640: rows arriving under the head row once
      // pushed the middle of the screen down by their height), and so does a
      // change above the top of the view — every visible row moved
      // together, nothing on screen changed.
      if (!live[0].c.held && !live[0].c.prefer && Math.abs(shift(hit)) > HAM_VIEW_PIN_TOGETHER_PX &&
          !(arrivedAbove && arrivedAbove(hit.top))) {
        const steady = shown.filter(a => a !== hit && a.c.top < hit.c.top && Math.abs(shift(a)) <= HAM_VIEW_PIN_TOGETHER_PX)
          .sort((a, b) => a.c.top - b.c.top)[0];
        if (steady) return { key: steady.c.key, delta: 0 };
      }
      return { key: hit.c.key, delta: shift(hit) };
    }

    function hamViewPinPanel() {
      return typeof document !== 'undefined' ? document.getElementById('activity-monitor-panel') : null;
    }
    // What the list scrolls in: the monitor's own fixed-size box
    // (js/section-size.js), or null when it scrolls with the window. In its
    // box, every position the pin works with is measured from the top of
    // the box, and only scrolling inside the box counts: the box moving on
    // the page (the reader scrolling the page, a notice above the sections)
    // is not the pin's to correct.
    function hamViewPinScroller() {
      const panel = hamViewPinPanel();
      return panel && typeof sectionScrollerOf === 'function' ? sectionScrollerOf(panel) : null;
    }
    // The viewport y that row positions are measured from.
    function hamViewPinOrigin() {
      const s = hamViewPinScroller();
      return s ? s.getBoundingClientRect().top : 0;
    }
    function hamViewPinScrollPos() {
      const s = hamViewPinScroller();
      return s ? s.scrollTop : window.scrollY;
    }
    // Scroll the list by delta pixels. Returns the pixels moved. What it
    // wrote is noted (hamViewPinNoteSelfScroll) so its own scroll event is
    // not taken for the reader's.
    function hamViewPinScrollBy(delta) {
      const s = hamViewPinScroller();
      if (s) {
        const before = s.scrollTop;
        s.scrollTop = before + delta;
        hamViewPinNoteSelfScroll(s, s.scrollTop);
        return s.scrollTop - before;
      }
      const before = window.scrollY;
      window.scrollBy({ top: delta, left: 0, behavior: 'instant' });
      hamViewPinNoteSelfScroll(document, window.scrollY);
      return window.scrollY - before;
    }
    // The top edge of whatever is fixed over the bottom of the list (the
    // phone's bottom bar), or the viewport's own bottom.
    function hamViewPinChromeTop() {
      const bar = document.getElementById('oc-bottom-bar');
      if (!bar || getComputedStyle(bar).position !== 'fixed') return window.innerHeight;
      const r = bar.getBoundingClientRect();
      return r.height > 0 && r.top > window.innerHeight / 2 ? r.top : window.innerHeight;
    }
    // The part of the viewport the list shows in, as { top, bottom } measured
    // from hamViewPinOrigin(): between the bars stuck over the list and the
    // bottom of the viewport, and inside the monitor's box when it has one.
    function hamViewPinView() {
      let top = hamViewPinChromeBottom(), bottom = hamViewPinChromeTop();
      const s = hamViewPinScroller();
      if (!s) return { top, bottom };
      const r = s.getBoundingClientRect();
      const bar = s.querySelector(':scope > .sec-resize');
      const edge = bar && bar.getClientRects().length ? bar.getBoundingClientRect().top : r.bottom;
      top = Math.max(top, r.top);
      bottom = Math.min(bottom, edge);
      return { top: top - r.top, bottom: bottom - r.top };
    }
    // The bottom edge of whatever is stuck over the top of the list: the
    // navbar, the monitor's sticky bar, the column header.
    function hamViewPinChromeBottom() {
      let bottom = 0;
      const half = window.innerHeight / 2;
      const box = hamViewPinScroller();
      const boxed = !!box, boxTop = box ? box.getBoundingClientRect().top : 0;
      const nodes = document.querySelectorAll('#oc-topbar, #activity-monitor-sticky, #activity-monitor-attn-line, #activity-monitor-panel > .ham-cols');
      for (let i = 0; i < nodes.length; i++) {
        const pos = getComputedStyle(nodes[i]).position;
        if (pos !== 'sticky' && pos !== 'fixed') continue;
        const r = nodes[i].getBoundingClientRect();
        if (boxed && nodes[i].id !== 'oc-topbar') { if (r.height > 0 && r.bottom > bottom && r.top - boxTop < half) bottom = r.bottom; continue; }
        if (r.height > 0 && r.top < half && r.bottom < half && r.bottom > bottom) bottom = r.bottom;
      }
      return bottom;
    }
    // The row the open row menu acts on: the ONE row followed wherever a
    // refresh puts it, so the menu stays on its row. '' when no menu is open
    // (or it acts on a selection). A pressed, focused or hovered row is not
    // held: the refresh that answers the viewer's own action re-sorts it,
    // and the view does not chase it (hivecommons/hive#27307).
    function hamViewPinMenuKey() {
      try {
        if (typeof _stageTrackerMenu !== 'undefined' && _stageTrackerMenu && _stageTrackerMenu.items && _stageTrackerMenu.items.length === 1 && typeof stageTrackerItemKey === 'function') return stageTrackerItemKey(_stageTrackerMenu.items[0]);
      } catch (e) { /* menu state is optional */ }
      return '';
    }
    // The row the viewer is acting on: the open row menu's, the focused
    // one, the one they last pressed, the one under the pointer, or one they
    // expanded. '' when none. A preferred row that is not on screen is
    // ignored by hamViewPinPick.
    function hamViewPinPreferKey(panel) {
      const menu = hamViewPinMenuKey();
      if (menu) return menu;
      const a = document.activeElement;
      const focused = a && a !== document.body && panel.contains(a) && a.closest ? a.closest('.ham-row[data-ham-key]') : null;
      if (focused) return focused.getAttribute('data-ham-key');
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      if (_hamViewPinTouched.key && now - _hamViewPinTouched.at < HAM_VIEW_PIN_TOUCHED_MS) return _hamViewPinTouched.key;
      const hovered = panel.querySelector('.ham-row[data-ham-key]:hover');
      if (hovered) return hovered.getAttribute('data-ham-key');
      // A row the viewer opened (its details or its notes) is the one being read.
      const open = panel.querySelector('.ham-row[data-ham-key] [aria-expanded="true"]');
      const opened = open && open.closest ? open.closest('.ham-row[data-ham-key]') : null;
      return opened ? opened.getAttribute('data-ham-key') : '';
    }
    function hamViewPinRowTop(panel, key) {
      const safe = (window.CSS && CSS.escape) ? CSS.escape(key) : String(key).replace(/["\\]/g, '\\$&');
      const row = panel.querySelector(`.ham-row[data-ham-key="${safe}"]:not(.ham-leaving)`);
      if (!row) return null;
      const r = row.getBoundingClientRect();
      return r.height > 0 ? r.top - hamViewPinOrigin() : null;
    }

    // Measure the rows and remember the candidates. Returns the pin, or null
    // when no tracker row is on screen.
    // keepKey is the row the last correction anchored on: an automatic
    // re-measure keeps it in the lead while it is still on screen. A
    // different row takes the lead only on something the viewer did (a
    // press, focus, the pointer entering a row, a scroll), which measures
    // afresh. Otherwise a pressed row that comes back from a re-read one row
    // lower, while the row that stood in for it is still collapsing out,
    // would be adopted at that passing offset and the view dragged to keep
    // it there (measured: 84px, left in place after the list had settled).
    // Held is read from the live menu state on every measure, so it ends the
    // moment the menu closes — the refresh that answers the action the menu
    // was used for does not chase the row (hivecommons/hive#27307).
    function hamViewPinCapture(keepKey) {
      const pin = hamViewPinMeasure(keepKey);
      hamViewPinOwn();
      return pin;
    }
    // While a tracker row is pinned the pin is the one owner of the scroll
    // position for the whole page, so the browser's own scroll anchoring
    // stands down everywhere (html.ham-view-pinned in css/tracker.css), not
    // only inside the monitor. With the monitor alone excluded the browser
    // still anchors on a node outside it, and the pin cannot tell that
    // adjustment from the viewer scrolling. Measured in WebKit after a full
    // re-render: the browser moved the window 995px with the list on screen
    // and then one row's height on every arrival above, each time moving the
    // rows the reader was on (hivecommons/hive#27337). The class is only
    // written when the answer changes.
    let _hamViewPinOwning = false;
    function hamViewPinOwn() {
      const on = !!_hamViewPin;
      if (on === _hamViewPinOwning) return;
      _hamViewPinOwning = on;
      const root = typeof document !== 'undefined' ? document.documentElement : null;
      if (root && root.classList) root.classList.toggle('ham-view-pinned', on);
    }
    function hamViewPinMeasure(keepKey) {
      const panel = hamViewPinPanel();
      // A list pinned in its own box that is not drawn for a moment (its
      // section hidden and shown again) keeps its pin: the box comes back at
      // its top and the rows are put back where they were.
      if (panel && !panel.getClientRects().length && _hamViewPin && _hamViewPin.boxed) return _hamViewPin;
      if (!panel || !panel.getClientRects().length) { _hamViewPin = null; return null; }
      const pr = panel.getBoundingClientRect();
      if (pr.bottom <= 0 || pr.top >= window.innerHeight) { _hamViewPin = null; return null; }
      const nodes = panel.querySelectorAll('.ham-row[data-ham-key]');
      const rows = [], origin = hamViewPinOrigin();
      for (let i = 0; i < nodes.length; i++) {
        const r = nodes[i].getBoundingClientRect();
        rows.push({ key: nodes[i].getAttribute('data-ham-key'), top: r.top - origin, bottom: r.bottom - origin, leaving: nodes[i].classList.contains('ham-leaving') });
      }
      const view = hamViewPinView();
      const viewTop = view.top, viewBottom = view.bottom;
      const keys = {};
      for (let i = 0; i < rows.length; i++) if (rows[i].key) keys[rows[i].key] = true;
      const kept = typeof keepKey === 'string' && keepKey ? rows.find(r => r.key === keepKey && !r.leaving && r.bottom > viewTop && r.top < viewBottom) : null;
      // The row the viewer is on (menu, focus, press, pointer, opened) leads
      // when there is one: it is marked on the candidate so a correction
      // holds it through anything, on screen included (#27798's rule is for
      // the rows a plain reading falls back to).
      const prefer = hamViewPinPreferKey(panel);
      const cands = hamViewPinPick(rows, viewTop, viewBottom, kept ? kept.key : prefer, HAM_VIEW_PIN_NEIGHBOURS, hamViewPinMenuKey());
      if (cands.length && prefer && cands[0].key === prefer) cands[0].prefer = true;
      // In its own box, a list with no rows at all (the skeleton of a
      // re-read, a hive that is starting) keeps the pin it had: when the rows
      // are drawn again they go back where they were, instead of the list
      // being left at the top of its box.
      if (!cands.length && !nodes.length && _hamViewPin && hamViewPinScroller()) return _hamViewPin;
      _hamViewPin = cands.length ? { cands, scrollY: hamViewPinScrollPos(), boxed: !!hamViewPinScroller(), keys: keys } : null;
      return _hamViewPin;
    }
    // True while a tracker row is the viewer's anchor: the section anchors
    // (captureScrollAnchor, the scroll stabilizer) stand down for it.
    function hamViewPinActive() { return !!_hamViewPin; }
    // The pin as it stands, for a caller that notes where the window is at
    // the start of its own work (captureScrollAnchor) and hands that back in
    // hamViewPinSince when the work is done.
    function hamViewPinCurrent() { return _hamViewPin; }
    // mark is { scrollY, pin } from the start of the caller's task. The
    // viewer cannot scroll in the middle of a task, so if the window is
    // somewhere else now the browser put it there, and that is a shift to
    // correct like any other, not scrolling to be left alone. Measured in
    // WebKit: while a full status frame re-renders the page the window is
    // reset to 0 (Chromium keeps its offset), the pin read those 10,000px
    // as the viewer's own scrolling, and the reader was left at the top of
    // the dashboard (hivecommons/hive#27337). The pin's baseline is moved by
    // what the browser did, so the next correction undoes it. Only while the
    // pin is still the one the mark was taken with: a correction since then
    // has measured afresh. Returns the pixels the browser moved the window.
    function hamViewPinSince(mark) {
      const pin = _hamViewPin;
      if (!pin || !mark || mark.pin !== pin || !Number.isFinite(mark.scrollY)) return 0;
      mark.pin = null;
      // In its own box the list does not move when the window does.
      if (hamViewPinScroller()) return 0;
      const forced = window.scrollY - mark.scrollY;
      if (Math.abs(forced) < HAM_VIEW_PIN_MIN_DELTA_PX) return 0;
      pin.scrollY += forced;
      return forced;
    }
    // The list's box was scrolled by the browser, not the reader (its content
    // got shorter and the position was pulled back): the pin's baseline moves
    // with it, so the next correction puts the rows back.
    function hamViewPinForced() {
      const pin = _hamViewPin;
      if (!pin) return 0;
      pin.scrollY = hamViewPinScrollPos();
      return hamViewPinApply();
    }
    // True for the scroll event the pin's own correction produced. The row
    // menu closes on a window scroll; a correction keeps the row (and so the
    // menu on it) exactly where it was, so it is not a reason to close.
    function hamViewPinSelfScrolling() {
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      return now - _hamViewPinSelfScrollAt < 250;
    }
    // A view change the viewer asked for (filter, sort, page, grouping): the
    // rows are a different list, so nothing is carried over.
    function hamViewPinDrop() { _hamViewPin = null; _hamViewPinLost = null; }
    function hamViewPinHeld() {
      // A sidebar or hash navigation owns the scroll until it settles.
      if (typeof _hashScrollPending !== 'undefined' && _hashScrollPending) return true;
      return typeof ocScrollSettleActive === 'function' && ocScrollSettleActive();
    }

    // True when a row that was not drawn at the capture is on screen above
    // the given viewport top now: new content arrived between the head of
    // the view and the anchor, and the anchor is held for it (#27640) — the
    // on-screen rule in hamViewPinDelta is for rows that changed size, not
    // rows that arrived (#27798).
    function hamViewPinArrivedAbove(pin, panel) {
      if (!pin.keys || !panel || !panel.querySelectorAll) return null;
      return function(hitTop) {
        const nodes = panel.querySelectorAll('.ham-row[data-ham-key]');
        const origin = hamViewPinOrigin();
        const view = hamViewPinView();
        for (let i = 0; i < nodes.length; i++) {
          const k = nodes[i].getAttribute('data-ham-key');
          if (!k || pin.keys[k]) continue;
          const r = nodes[i].getBoundingClientRect();
          if (!r || r.height <= 0) continue;
          const top = r.top - origin;
          if (top < hitTop && r.bottom - origin > view.top && top < view.bottom) return true;
        }
        return false;
      };
    }

    // Put the anchor row back where it was. Returns the pixels scrolled.
    // light (the per-frame follow) skips the re-measure when nothing moved.
    function hamViewPinApply(light) {
      if (_hamViewPinLost && hamViewPinScroller() && !hamViewPinHeld()) {
        const lostPanel = hamViewPinPanel();
        const back = lostPanel ? hamViewPinDelta(_hamViewPinLost.cands, key => hamViewPinRowTop(lostPanel, key), 0, null, function() { return true; }) : null;
        if (back) {
          _hamViewPinLost = null;
          const went = Math.abs(back.delta) >= HAM_VIEW_PIN_MIN_DELTA_PX ? hamViewPinScrollBy(back.delta) : 0;
          if (went) _hamViewPinSelfScrollAt = typeof performance !== 'undefined' ? performance.now() : Date.now();
          hamViewPinCapture(back.key);
          return went;
        }
      }
      const pin = _hamViewPin;
      if (!pin) { hamViewPinCapture(); return 0; }
      if (hamViewPinHeld()) { hamViewPinCapture(); return 0; }
      const panel = hamViewPinPanel();
      if (!panel) { _hamViewPin = null; hamViewPinOwn(); return 0; }
      // In its own box the reader's scrolling always measures afresh (the
      // scroll listener), so a position that differs with no input from them
      // was moved by the browser (the list got shorter for a moment, the box
      // was hidden and shown): nothing of it is netted out, it is undone.
      const boxed = !!hamViewPinScroller();
      const readerScrolled = boxed && typeof sectionReaderScrolling === 'function' && !sectionReaderScrolling() ? 0 : hamViewPinScrollPos() - pin.scrollY;
      const hit = hamViewPinDelta(pin.cands, key => hamViewPinRowTop(panel, key), readerScrolled, hamViewPinView(), hamViewPinArrivedAbove(pin, panel));
      // In its own box, rows that all left at once (a list that came back
      // short for one poll) are remembered: if they are drawn again before the
      // reader scrolls, the list goes back to them.
      if (!hit) { if (pin.boxed) _hamViewPinLost = pin; hamViewPinCapture(); return 0; }
      let moved = 0;
      if (light && Math.abs(hit.delta) < HAM_VIEW_PIN_MIN_DELTA_PX) return 0;
      if (Math.abs(hit.delta) >= HAM_VIEW_PIN_MIN_DELTA_PX) {
        moved = hamViewPinScrollBy(hit.delta);
        if (moved) _hamViewPinSelfScrollAt = typeof performance !== 'undefined' ? performance.now() : Date.now();
      }
      // Re-measure the candidates (rows came and went), but keep the anchor's
      // own target: what the scroll could not reach (a sub-pixel remainder,
      // the end of the document) stays owed instead of being forgotten, so
      // many small corrections never add up to a drift.
      const owed = hit.delta - moved;
      const next = hamViewPinCapture(hit.key);
      if (next && Math.abs(owed) >= 0.01 && Math.abs(owed) < window.innerHeight) {
        for (const c of next.cands) c.top -= owed;
      }
      return moved;
    }

    function hamViewPinFollowFrame() {
      const now = performance.now();
      if (now >= _hamViewPinFollowUntil || document.hidden) { _hamViewPinFollowing = false; return; }
      hamViewPinApply(true);
      requestAnimationFrame(hamViewPinFollowFrame);
    }
    // Something changed: correct now (before the next paint) and keep
    // correcting on every frame while animations and late layout play out.
    function hamViewPinKick() {
      // No tracker row on screen: nothing to hold. The dashboard changes
      // somewhere on most frames, so only look again once per frame for the
      // list having come into view.
      if (!_hamViewPin) {
        if (_hamViewPinLookQueued || typeof requestAnimationFrame !== 'function') return;
        _hamViewPinLookQueued = true;
        requestAnimationFrame(function() { _hamViewPinLookQueued = false; if (!_hamViewPin) hamViewPinCapture(); });
        return;
      }
      hamViewPinApply();
      if (typeof requestAnimationFrame !== 'function') return;
      _hamViewPinFollowUntil = performance.now() + HAM_VIEW_PIN_FOLLOW_MS;
      if (_hamViewPinFollowing) return;
      _hamViewPinFollowing = true;
      requestAnimationFrame(hamViewPinFollowFrame);
    }

    // The run-activity timers (governor-view.js) rewrite their labels every
    // 1000ms, shorter than the 1200ms follow window: kicking on them would
    // keep the per-frame correction loop running for as long as a run is on
    // screen. A mutation batch that is nothing but those ticks is corrected
    // once, and the loop is left to end on its own.
    function hamViewPinMutated(records) {
      const tick = r => {
        const el = r.target.nodeType === 1 ? r.target : r.target.parentElement;
        return !!(el && el.closest && el.closest('[data-run-activity-elapsed], [data-run-activity-last]'));
      };
      // Rows come and go with every render: watch the ones now drawn.
      hamViewPinWatchRows();
      if (records.every(tick)) { hamViewPinApply(); return; }
      hamViewPinKick();
    }

    // One scroll event, from the window or the monitor's own box. The pin's
    // own corrections are told apart from the reader's scrolling by the
    // position they land on (hamViewPinOwnScroll), not by when they come: a
    // scrollbar drag sends no wheel, touch or key event to the page at all,
    // so a drag that began right after a correction could not be told apart
    // in time and was undone by the next correction frame
    // (hivecommons/hive#27798).
    function hamViewPinScrollEvent(e) {
      const t = e && e.target;
      if (t !== document && t !== hamViewPinScroller()) return;
      const top = t === document ? window.scrollY : (t && typeof t.scrollTop === 'number' ? t.scrollTop : 0);
      if (_hamViewPin && hamViewPinOwnScroll(t, top)) return;
      // The box scrolled with no input from the reader: the browser pulled
      // it back because the list got shorter for a moment. Not theirs, so
      // it is undone like any other shift.
      if (t !== document && _hamViewPin && typeof sectionReaderScrolling === 'function' && !sectionReaderScrolling()) { hamViewPinForced(); return; }
      if (t !== document) _hamViewPinLost = null;
      hamViewPinCapture();
    }

    // A row can gain or lose a line with no DOM write the mutation observer
    // sees (a reflow from a width change, content-visibility drawing a row
    // it had skipped): the rows below it moved and nothing kicked the pin,
    // so they stayed moved (hivecommons/hive#27798). Every row is watched
    // for a size change; observe() is idempotent, so re-walking after the
    // mutations that replace rows is safe.
    let _hamViewPinRowObserver = null;
    function hamViewPinWatchRows() {
      if (!_hamViewPinRowObserver) return;
      const panel = hamViewPinPanel();
      if (!panel || !panel.querySelectorAll) return;
      Array.prototype.forEach.call(panel.querySelectorAll('.ham-row[data-ham-key]'), function(r) { _hamViewPinRowObserver.observe(r); });
    }

    function initHamViewPin() {
      if (_hamViewPinObserver || typeof MutationObserver === 'undefined') return;
      // Mutation callbacks run as a microtask after the script that changed
      // the DOM and before the browser paints, so the correction lands in
      // the same frame as the change.
      _hamViewPinObserver = new MutationObserver(hamViewPinMutated);
      _hamViewPinObserver.observe(document.body || document.documentElement, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['class', 'style', 'hidden', 'open'] });
      if (typeof ResizeObserver !== 'undefined') {
        _hamViewPinRowObserver = new ResizeObserver(function() { hamViewPinKick(); });
        hamViewPinWatchRows();
      }
      // The viewer's own scrolling picks new rows to hold; a correction's
      // scroll event re-measures too, which is harmless.
      // Caught on the way down: the window's scroll and the scroll of the
      // monitor's own box (an element's scroll event does not bubble).
      document.addEventListener('scroll', hamViewPinScrollEvent, { capture: true, passive: true });
      // A viewport resize (rotation, a window drag, a phone's address bar
      // sliding) re-flows what is above the list: sections sized in viewport
      // units grow and shrink with it. The anchor row's target is its offset
      // from the top of the viewport, which a resize does not change, so the
      // pin is kept and applied rather than dropped; measured on the phone
      // layout, dropping it let the list move 104px per address bar slide.
      window.addEventListener('resize', hamViewPinKick, { passive: true });
      if (window.visualViewport && typeof window.visualViewport.addEventListener === 'function') window.visualViewport.addEventListener('resize', hamViewPinKick, { passive: true });
      // Layout that changes with no DOM write: a CSS animation or transition
      // starting, an image or a font arriving.
      document.addEventListener('animationstart', hamViewPinKick, true);
      document.addEventListener('transitionrun', hamViewPinKick, true);
      document.addEventListener('load', hamViewPinKick, true);
      if (document.fonts && typeof document.fonts.addEventListener === 'function') document.fonts.addEventListener('loadingdone', hamViewPinKick);
      // The pointer or focus moving to another row makes that row the one to hold.
      document.addEventListener('focusin', hamViewPinCapture, true);
      document.addEventListener('pointerdown', function(e) {
        const row = e.target && e.target.closest ? e.target.closest('#activity-monitor-panel .ham-row[data-ham-key]') : null;
        if (!row) return;
        _hamViewPinTouched = { key: row.getAttribute('data-ham-key'), at: performance.now() };
        hamViewPinCapture();
      }, { capture: true, passive: true });
      document.addEventListener('pointerover', function(e) {
        const row = e.target && e.target.closest ? e.target.closest('#activity-monitor-panel .ham-row[data-ham-key]') : null;
        if (row && (!_hamViewPin || _hamViewPin.cands[0].key !== row.getAttribute('data-ham-key'))) hamViewPinCapture();
      }, { capture: true, passive: true });
      hamViewPinCapture();
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initHamViewPin);
      else queueMicrotask(initHamViewPin);
    }
