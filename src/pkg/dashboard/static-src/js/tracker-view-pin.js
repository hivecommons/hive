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
    // screen. It remembers where a short list of rows sits (the row pressed
    // or with the open menu, else the first row shown whole; then the
    // rows below it, then the ones above), and after anything changes it
    // puts the first of them that still exists back at the same viewport
    // offset. Positions are compared net of the viewer's own scrolling, so
    // wheel, touch momentum and keyboard scrolling are never fought: a row's
    // target moves with every pixel the window scrolled since the capture.
    // Native scroll anchoring is turned off for the section in CSS
    // (overflow-anchor: none) so the two never double-count.
    //
    // Only the row with its open menu is HELD — followed wherever a refresh
    // puts it, so the menu stays on its row. A row the viewer pressed is
    // preferred but never held: the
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
    // The pin whose rows, most of them, left the list at once (boxed list
    // only), and how long it is waited for: a hive that is starting, or one
    // poll that read half, draws a short list and then the whole one again.
    let _hamViewPinLost = null;
    const HAM_VIEW_PIN_LOST_MS = 120000;
    function hamViewPinLose(pin) {
      // The first one lost is the reader's place; what is on screen since then
      // is only where the short list left them.
      if (!_hamViewPinLost) _hamViewPinLost = Object.assign({}, pin, { hold: _hamPageUsed, at: typeof performance !== 'undefined' ? performance.now() : Date.now() });
    }
    // True when fewer than half of the rows the pin saw on screen are drawn.
    // There is no place to hold then: following the one or two that are left
    // threw a reader in the middle of the list to its top, for good.
    function hamViewPinScattered(panel, pin) {
      if (pin.cands[0].held) return false;
      const shown = pin.cands.filter(c => c.shown);
      return shown.filter(c => hamViewPinRowTop(panel, c.key) != null).length * 2 < shown.length;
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
      // The row at the head of the view leads: the first one shown whole, or
      // the one the sticky chrome cuts when none is. What is on screen then
      // moves only for a change on screen. With the row nearest the middle
      // leading, a row between the head and the middle that gained or lost a
      // line scrolled the list (measured: 1500 to 1468 with nobody touching
      // it, hivecommons/hive#27798). After it come the rows below it, then the
      // ones above, nearest first: when the anchor leaves, the row that was
      // under it keeps its place.
      const lead = (preferKey ? visible.find(r => r.key === preferKey) : null) || visible.find(r => r.top >= viewTop) || visible[visible.length - 1];
      const at = live.indexOf(lead), first = live.indexOf(visible[0]), last = live.indexOf(visible[visible.length - 1]);
      const order = live.slice(at, last + 1 + n).concat(live.slice(Math.max(0, first - n), at).reverse());
      const out = [], seen = {};
      for (const r of order) {
        if (seen[r.key]) continue;
        seen[r.key] = true;
        out.push({ key: r.key, top: r.top, held: r.key === heldKey, shown: r.bottom > viewTop && r.top < viewBottom });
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
    const HAM_VIEW_PIN_TOGETHER_PX = 2;
    // About a row: holding one that moved no further than this throws nobody.
    const HAM_VIEW_PIN_NEAR_PX = 120;
    function hamViewPinDelta(cands, topOf, scrolled, view) {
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
      // A re-sort alone is not a reason to scroll. When rows sort from the
      // screen to above its first rows, those first rows stayed in order and
      // are pushed down by what landed above them: holding them scrolls the
      // page by that much and moves everything below, which had not moved.
      // Measured on a replay of a live hive with nobody touching the page:
      // three rows sorted above the two at the head of the screen, the six
      // rows under them stood still, and the page scrolled 261px down to
      // hold the two (463px up before #27307, which followed one of the
      // three). So after a re-sort, when at least as many of the rows on screen have
      // not moved at all as would be held by following the anchor, the page is
      // left where it is and the first of those rows becomes the anchor
      // (hivecommons/hive#27337). view is the part of the viewport the list
      // shows in ({ top, bottom }); without it every candidate counts.
      // The same when the anchor left and another row took its slot, which
      // pushed the row under it down: the rows above did not move.
      const slotTaken = live[0].c !== cands[0] && shift(hit) > 0;
      if ((stayed.length < live.length || slotTaken) && Math.abs(shift(hit)) > HAM_VIEW_PIN_TOGETHER_PX) {
        const lo = view && Number.isFinite(view.top) ? view.top : -Infinity;
        const hi = view && Number.isFinite(view.bottom) ? view.bottom : Infinity;
        const shown = stayed.filter(a => a.c.top - off >= lo && a.c.top - off < hi);
        const still = shown.filter(a => Math.abs(shift(a)) <= HAM_VIEW_PIN_TOGETHER_PX);
        const held = shown.filter(a => Math.abs(shift(a) - shift(hit)) <= HAM_VIEW_PIN_TOGETHER_PX);
        // None of them was on screen: there is no row to take over.
        if (still.length && still.length >= held.length) hit = still[0];
        // Fewer than half of the rows that were on screen moved together: the
        // update dealt the list anew. Another group that is at least half of
        // them is held instead. With none, a row that is still near is held;
        // else there is no place to keep, and the list is not scrolled: following the few scrolled a reader at the end
        // of the list back up (measured: 3713 to 3478 when nine rows
        // progressed in one update).
        else if (stayed.length < live.length) {
          // A row the bars cut counts too: it shows.
          const were = live.filter(a => a.c.shown || (a.c.top - off >= lo && a.c.top - off < hi));
          if (held.length * 2 < were.length) {
            const group = a => were.filter(b => Math.abs(shift(a) - shift(b)) <= HAM_VIEW_PIN_TOGETHER_PX).length;
            for (const a of were.slice().sort((x, y) => x.c.top - y.c.top)) if (group(a) > group(hit)) hit = a;
            if (group(hit) * 2 < were.length && Math.abs(shift(hit)) > HAM_VIEW_PIN_NEAR_PX) return { key: hit.c.key, delta: 0 };
          }
        }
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
    // The viewport y that row positions are measured from (sectionOrigin).
    function hamViewPinOrigin() {
      const s = hamViewPinScroller();
      return !s ? 0 : typeof sectionOrigin === 'function' ? sectionOrigin(s) : s.getBoundingClientRect().top;
    }
    function hamViewPinScrollPos() {
      const s = hamViewPinScroller();
      return s ? s.scrollTop : window.scrollY;
    }
    // Scroll the list by delta pixels. Returns the pixels moved.
    function hamViewPinScrollBy(delta) {
      const s = hamViewPinScroller();
      if (s) {
        const before = s.scrollTop;
        hamViewPinRoom(s, before + delta);
        s.scrollTop = before + delta;
        return s.scrollTop - before;
      }
      const before = window.scrollY;
      window.scrollBy({ top: delta, left: 0, behavior: 'instant' });
      return window.scrollY - before;
    }
    // Blank room under the list, so that the box can stand at `top`. A list
    // that got shorter below the reader cannot be scrolled as far any more:
    // the browser pulls the box back and every row on screen moves down. The
    // room is only what is missing, half a screen at most, and it goes as the
    // list grows or the reader scrolls up.
    let _hamViewPinRoomPx = 0;
    function hamViewPinRoom(s, top) {
      const foot = document.getElementById('activity-monitor-meta-foot');
      if (!foot || !foot.style || !Number.isFinite(s.scrollHeight)) return;
      const missing = Math.ceil(top + s.clientHeight - (s.scrollHeight - _hamViewPinRoomPx));
      const px = Math.max(0, Math.min(Math.floor(s.clientHeight / 2), missing));
      if (px === _hamViewPinRoomPx) return;
      _hamViewPinRoomPx = px;
      foot.style.marginBottom = px ? px + 'px' : '';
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
      const from = hamViewPinOrigin();
      return { top: top - from, bottom: bottom - from };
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
    // (or it acts on a selection). A pressed or focused row is not
    // held: the refresh that answers the viewer's own action re-sorts it,
    // and the view does not chase it (hivecommons/hive#27307).
    function hamViewPinMenuKey() {
      try {
        if (typeof _stageTrackerMenu !== 'undefined' && _stageTrackerMenu && _stageTrackerMenu.items && _stageTrackerMenu.items.length === 1 && typeof stageTrackerItemKey === 'function') return stageTrackerItemKey(_stageTrackerMenu.items[0]);
      } catch (e) { /* menu state is optional */ }
      return '';
    }
    // The row the viewer is on: the open row menu's, or the one they just
    // pressed. '' when none: the row at the head of the view leads. A focused
    // or expanded row does not: it stays so long after the reader has moved
    // on. Nor does the one under the pointer, which after a wheel turn is just
    // where the mouse was left: a row closing between the head and the pointer
    // pulled everything above it down (hivecommons/hive#28759). A preferred row
    // that is not on screen is ignored by hamViewPinPick.
    function hamViewPinPreferKey() {
      const menu = hamViewPinMenuKey();
      if (menu) return menu;
      return hamViewPinPressed();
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
      // Only the room that is still needed: none of it is on screen to miss.
      if (_hamViewPinRoomPx && hamViewPinScroller()) hamViewPinRoom(hamViewPinScroller(), hamViewPinScrollPos());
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
      const kept = typeof keepKey === 'string' && keepKey ? rows.find(r => r.key === keepKey && !r.leaving && r.bottom > viewTop && r.top < viewBottom) : null;
      const cands = hamViewPinPick(rows, viewTop, viewBottom, kept ? kept.key : hamViewPinPreferKey(), HAM_VIEW_PIN_NEIGHBOURS, hamViewPinMenuKey());
      // In its own box, a list with no rows at all (the skeleton of a
      // re-read, a hive that is starting) keeps the pin it had: when the rows
      // are drawn again they go back where they were, instead of the list
      // being left at the top of its box. The same while the last rows are
      // still collapsing out of it.
      if (!cands.length && rows.every(r => r.leaving) && _hamViewPin && hamViewPinScroller()) return _hamViewPin;
      _hamViewPin = cands.length ? { cands, scrollY: hamViewPinScrollPos(), boxed: !!hamViewPinScroller(), atTop: hamViewPinAtTop() } : null;
      return _hamViewPin;
    }
    // The reader at the top of the monitor's box stays there: what arrives
    // first in the list, or a notice above it, is what they are there to see.
    function hamViewPinAtTop() {
      const s = hamViewPinScroller();
      return !!s && s.scrollTop <= 0 && !hamViewPinMenuKey() && !hamViewPinPressed();
    }
    // Put the monitor's box back at its top. Returns the pixels scrolled.
    function hamViewPinHoldTop() {
      const s = hamViewPinScroller(), was = s.scrollTop;
      if (was > 0) { s.scrollTop = 0; _hamViewPinSelfScrollAt = typeof performance !== 'undefined' ? performance.now() : Date.now(); }
      hamViewPinCapture();
      return -was;
    }
    function hamViewPinPressed() {
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      return _hamViewPinTouched.key && now - _hamViewPinTouched.at < HAM_VIEW_PIN_TOUCHED_MS ? _hamViewPinTouched.key : '';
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
      pin.forced = true;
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
    // The viewer asked for the top of the monitor (its entry in the left
    // menu): no row is held, and the list stays at its top through every
    // refresh until they scroll it, or press a row.
    let _hamViewPinTop = false;
    function hamViewPinToTop() {
      hamViewPinDrop();
      _hamViewPinTouched = { key: '', at: 0 };
      _hamViewPinTop = true;
      const s = hamViewPinScroller();
      if (s) s.scrollTop = 0;
      hamViewPinCapture();
    }
    // The monitor goes back to a place inside its list (js/one-section.js): the
    // stay-at-the-top above is over, and the next measure takes a new row.
    function hamViewPinFree() {
      _hamViewPinTop = false;
      hamViewPinDrop();
    }
    // The viewer turned to a row (pressed it, focused in it):
    // measure afresh. What changed since the last measure is put right first:
    // a render that moves the focus gets here before the observer does, and
    // measuring at once would take the shifted rows for where they belong.
    function hamViewPinTurn(row) {
      if (row) _hamViewPinTop = false;
      hamViewPinApply();
      hamViewPinCapture();
    }
    // The window (box false) or the monitor's own box scrolled.
    function hamViewPinScrolled(box) {
      const pin = _hamViewPin;
      // The scroll event of the pin's own correction. In a box it is told by
      // the position too: a reader scrolling right after a correction was
      // taken for it, and the next refresh undid their scrolling.
      if (pin && hamViewPinSelfScrolling() && (!box || Math.abs(hamViewPinScrollPos() - pin.scrollY) < 1)) return;
      // The box scrolled with no input from the reader: the browser pulled
      // it back because the list got shorter for a moment. Not theirs, so
      // it is undone like any other shift.
      if (box && pin && typeof sectionReaderScrolling === 'function' && !sectionReaderScrolling()
        && !(typeof sectionScrollUnseen === 'function' && sectionScrollUnseen(hamViewPinScroller(), pin.scrollY))) { hamViewPinForced(); return; }
      if (box) { _hamViewPinLost = null; if (hamViewPinScrollPos() > 0) _hamViewPinTop = false; }
      hamViewPinCapture();
    }
    function hamViewPinHeld() {
      // A sidebar or hash navigation owns the scroll until it settles.
      if (typeof _hashScrollPending !== 'undefined' && _hashScrollPending) return true;
      // It scrolls the page; rows in the monitor's own box are held through it.
      if (hamViewPinScroller()) return false;
      return typeof ocScrollSettleActive === 'function' && ocScrollSettleActive();
    }

    // Put the anchor row back where it was. Returns the pixels scrolled.
    // The one place a change to the list is made up for. The anchor and its
    // offset were noted before the change (hamViewPinCapture); every way the
    // list can change ends here, before the change is painted:
    //   - any DOM write, whichever function made it (a full render, a row or
    //     label patched in place, a class, style or text change): the
    //     MutationObserver, hamViewPinMutated;
    //   - a size change with no DOM write (a font, a late image, a container
    //     query): the section's ResizeObserver (js/section-size.js), and the
    //     load, font and animation events in initHamViewPin;
    //   - a page-wide status frame: restoreScrollAnchor (refresh.js);
    //   - a window resize: hamViewPinKick.
    // In the monitor's own box only the box is scrolled, never the page.
    // light (the per-frame follow) skips the re-measure when nothing moved.
    function hamViewPinApply(light) {
      if (_hamViewPinTop && hamViewPinScroller() && !hamViewPinMenuKey()) return hamViewPinHoldTop();
      if (_hamViewPinLost && hamViewPinScroller() && !hamViewPinHeld()) {
        const lostPanel = hamViewPinPanel();
        const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
        if (now - _hamViewPinLost.at > HAM_VIEW_PIN_LOST_MS) _hamViewPinLost = null;
        const back = lostPanel && _hamViewPinLost && !hamViewPinScattered(lostPanel, _hamViewPinLost) ? hamViewPinDelta(_hamViewPinLost.cands, key => hamViewPinRowTop(lostPanel, key), 0, null) : null;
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
      // The list is not scrolled while the reader is scrolling it: Safari
      // scrolls on another thread, and a position written meanwhile threw the
      // list back 228px and cut their scroll short. No update is drawn then
      // (hamUpdateWaits); what else moves is taken as it is.
      if (!pin.forced && hamReaderScrolling()) { hamViewPinCapture(); return 0; }
      if (hamViewPinHeld()) { hamViewPinCapture(); return 0; }
      const panel = hamViewPinPanel();
      if (!panel) { _hamViewPin = null; hamViewPinOwn(); return 0; }
      // In its own box the reader's scrolling always measures afresh (the
      // scroll listener), so a position that differs with no input from them
      // was moved by the browser (the list got shorter for a moment, the box
      // was hidden and shown): nothing of it is netted out, it is undone.
      const boxed = !!hamViewPinScroller();
      // Except down: the browser never moves a box down by itself, so that is
      // the reader's, a write to the page having come before its scroll event.
      const byNobody = boxed && typeof sectionReaderScrolling === 'function' && !sectionReaderScrolling()
        && !(hamViewPinScrollPos() > pin.scrollY && typeof sectionScrollUnseen === 'function' && sectionScrollUnseen(hamViewPinScroller(), pin.scrollY));
      const readerScrolled = byNobody ? 0 : hamViewPinScrollPos() - pin.scrollY;
      if (boxed && pin.atTop) {
        if (!(readerScrolled > 0)) return hamViewPinHoldTop();
        hamViewPinCapture();
        return 0;
      }
      if (boxed && !readerScrolled && hamViewPinScattered(panel, pin)) { hamViewPinLose(pin); hamViewPinCapture(); return 0; }
      const hit = hamViewPinDelta(pin.cands, key => hamViewPinRowTop(panel, key), readerScrolled, hamViewPinView());
      // In its own box, rows that all left at once (a list that came back
      // short for one poll) are remembered: if they are drawn again before the
      // reader scrolls, the list goes back to them.
      if (!hit) { if (pin.boxed) hamViewPinLose(pin); hamViewPinCapture(); return 0; }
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

    // ---- One gate for every update (hivecommons/hive#28759) ----
    // An update never changes what the reader is looking at. renderStageTracker
    // is the one function that draws the list, whatever asked for it (a poll, a
    // push, a timer, a star, a decision, a filter), and it asks here:
    //   1. hamUpdateWaits: not while the reader is scrolling, or has a row menu,
    //      a text selection or a note open in the list. The newest update waits
    //      and is drawn as soon as they are done.
    //   2. hamPageBegin, hamPageHold: which rows the page of the list holds.
    //   3. hamRowOnScreen: only what is on screen is animated; the rest changes
    //      at once.
    //   4. hamUpdateBegin, hamUpdateEnd: the rows are measured right before the
    //      draw and put back right after it, before it is painted.
    // What changes later without a draw goes through hamViewPinApply too. It
    // does not use the browser's scroll anchoring, which Safari does not have.
    const HAM_UPDATE_IDLE_MS = 200;
    const HAM_UPDATE_HELD_MS = 5000;
    // A menu or a selection left open does not stop the list for good.
    const HAM_UPDATE_WAIT_MAX_MS = 30000;
    const HAM_UPDATE_LOOK_MS = 100;
    let _hamUpdateWaiting = null;
    let _hamUpdateTimer = 0;
    function hamReaderScrolling() {
      if (typeof sectionReaderScrolledAt !== 'function') return false;
      const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
      const ago = now - sectionReaderScrolledAt();
      // A finger, or the scrollbar, still held after it last scrolled. Not for
      // ever: a button let go outside the window is never reported.
      return ago < HAM_UPDATE_IDLE_MS || (ago < HAM_UPDATE_HELD_MS && typeof _sectionInput !== 'undefined' && !!_sectionInput.down);
    }
    // The reader has something open in the list that an update would take away.
    function hamReaderBusy() {
      if (typeof _stageTrackerMenu !== 'undefined' && _stageTrackerMenu && _stageTrackerMenu.items) return true;
      const panel = hamViewPinPanel();
      if (!panel) return false;
      const sel = typeof window !== 'undefined' && window.getSelection ? window.getSelection() : null;
      if (sel && !sel.isCollapsed && sel.anchorNode && panel.contains(sel.anchorNode)) return true;
      const a = document.activeElement;
      return !!(a && a.matches && a.matches('textarea, [contenteditable], input:not([type="checkbox"]):not([type="button"])') && panel.contains(a));
    }
    // True when this draw has to wait; it is kept and drawn later. A draw the
    // reader asked for (another filter, order, page or view) never waits. One
    // without new data, such as the answer to their own click, waits only for
    // their scrolling.
    function hamUpdateWaits(data, countRefresh, readers) {
      if (readers || !_hamViewPin || document.hidden) return false;
      const was = _hamUpdateWaiting, fresh = !!data && data !== _stageTracker;
      if (hamUpdateLate(was) || !(hamReaderScrolling() || (fresh && hamReaderBusy()))) return false;
      _hamUpdateWaiting = { data: fresh ? data : (was && was.data) || data, countRefresh: !!countRefresh || !!(was && was.countRefresh), since: was ? was.since : performance.now() };
      if (!_hamUpdateTimer) _hamUpdateTimer = setTimeout(hamUpdateResume, HAM_UPDATE_LOOK_MS);
      return true;
    }
    function hamUpdateLate(was) { return !!was && performance.now() - was.since > HAM_UPDATE_WAIT_MAX_MS; }
    // What a draw that goes ahead has to draw: new data, else what waited, and
    // that never gets lost: the hive does not send it twice. The answer to a
    // click leaves it waiting while a menu is still open.
    function hamUpdateTake(data, readers) {
      const was = _hamUpdateWaiting, fresh = !!data && data !== _stageTracker;
      if (was && was.data && !fresh && !readers && !hamUpdateLate(was) && hamReaderBusy()) return data;
      _hamUpdateWaiting = null;
      return fresh || !was || !was.data ? data : was.data;
    }
    // Around a draw. The reader cannot scroll in the middle of one, so where
    // the box is after it and not before is the browser's doing: a list that
    // got shorter pulled it back. Within a moment of a wheel turn that was
    // taken for the reader, and the list was left where it fell (305px).
    function hamUpdateBegin() {
      if (!_hamViewPin) return null;
      hamViewPinApply();
      return { pin: _hamViewPin, at: hamViewPinScrollPos() };
    }
    function hamUpdateEnd(mark) {
      if (!mark || !mark.pin || mark.pin !== _hamViewPin) return;
      const pulled = mark.at - hamViewPinScrollPos();
      if (pulled) mark.pin.scrollY += hamViewPinScrollBy(pulled) - pulled;
      mark.pin.forced = true;
      hamViewPinApply();
    }
    function hamUpdateResume() {
      _hamUpdateTimer = 0;
      const was = _hamUpdateWaiting;
      if (!was) return;
      const busy = hamReaderScrolling() || (was.data && hamReaderBusy());
      if (busy && !hamUpdateLate(was)) { _hamUpdateTimer = setTimeout(hamUpdateResume, HAM_UPDATE_LOOK_MS); return; }
      if (was.data) stageTrackerDraw(was.data); else renderStageTracker(undefined, was.countRefresh);
    }

    // The list is shown a page at a time, and a page used to be dealt anew on
    // every update: a row that left above brought another one in at the end.
    // For a reader near the end there was then no right answer. Holding the
    // rows moved the end away from them, holding the end moved the rows
    // (measured on a live hive: 26 times in 150s, 84 to 204px each). So near an
    // edge of the page, the number of rows between the reader and that edge
    // stays what it was, and both hold. Away from the edges the page is dealt
    // as always.
    let _hamPageDrawn = null; // { list, page, last, keys }: the page on screen
    let _hamPageHold = null; // the same and where the reader is, while the next one is dealt
    let _hamPageUsed = null; // the one the page on screen was dealt with
    function hamPageBegin(list, page) {
      _hamPageHold = null;
      const drawn = _hamPageDrawn, pin = _hamViewPin, panel = hamViewPinPanel();
      // The rows left all at once and can be back: with the page they were on.
      const lost = _hamViewPinLost && _hamViewPinLost.hold;
      if (lost && lost.list === list && lost.page === page) _hamPageHold = lost;
      if (!drawn || !pin || !panel || _hamViewPinLost || drawn.list !== list || drawn.page !== page || (page === 1 && pin.atTop)) return;
      const rows = Array.from(panel.querySelectorAll('.ham-row[data-ham-key]:not(.ham-leaving)'));
      if (!rows.length) return;
      const view = hamViewPinView(), origin = hamViewPinOrigin(), screen = view.bottom - view.top;
      const shown = pin.cands.filter(c => c.shown).sort((a, b) => a.top - b.top).map(c => c.key);
      _hamPageHold = Object.assign({ lead: pin.cands[0].key, shown,
        nearStart: rows[0].getBoundingClientRect().top - origin > view.top - screen,
        nearEnd: rows[rows.length - 1].getBoundingClientRect().bottom - origin < view.bottom + screen }, drawn);
    }
    function hamPageDrawn(list, page, last, keys) { _hamPageUsed = _hamPageHold; _hamPageHold = null; _hamPageDrawn = { list, page, last, keys }; }
    // Pure: at is each entry's { page, ... } as dealt, keys the entries' keys.
    // Returns at with the entries of `page` chosen for the reader in hold.
    function hamPageHold(at, keys, page, hold) {
      hold = hold === undefined ? _hamPageHold : hold;
      if (!hold || hold.page !== page || !at.length) return at;
      const index = new Map(keys.map((k, i) => [k, i]));
      const stay = hamPageStayed(hold.shown.filter(k => index.has(k)).map(k => ({ k, i: index.get(k) })));
      if (!stay.length) return at;
      const anchor = stay.find(s => s.k === hold.lead) || stay[0], was = hold.keys.indexOf(anchor.k);
      let first = at.findIndex(p => p.page === page), last = -1;
      at.forEach((p, i) => { if (p.page === page) last = i; });
      if (was < 0 || first < 0) return at;
      const dealt = last - first + 1;
      if (hold.nearEnd) {
        const end = anchor.i + hold.keys.length - 1 - was;
        last = hold.last || last === at.length - 1 ? Math.max(last, end) : end;
      }
      last = Math.min(at.length - 1, Math.max(last, stay[stay.length - 1].i));
      if (page > 1) first = Math.max(0, Math.min(hold.nearStart ? anchor.i - was : first, stay[0].i));
      if (last - first + 1 > 2 * Math.max(dealt, hold.keys.length)) return at;
      return at.map((p, i) => Object.assign({}, p, { page: i < first ? Math.min(p.page, page - 1) : i > last ? Math.max(p.page, page + 1) : page }));
    }
    // Pure: the longest run of rows that are still in the order they were in.
    function hamPageStayed(rows) {
      const best = rows.map(() => 1), from = rows.map(() => -1);
      let end = -1;
      rows.forEach((r, i) => {
        for (let j = 0; j < i; j++) if (rows[j].i < r.i && best[j] + 1 > best[i]) { best[i] = best[j] + 1; from[i] = j; }
        if (end < 0 || best[i] > best[end]) end = i;
      });
      const out = [];
      for (let i = end; i >= 0; i = from[i]) out.unshift(rows[i]);
      return out;
    }
    // True when the row shows. Only such a row is animated: one that closes or
    // opens elsewhere shifted the list on every frame while it did. Read from
    // the pin, not from the page: a draw asks while rows are being swapped, and
    // measuring a list that is short for that moment pulls its box up.
    function hamRowOnScreen(node) {
      if (!_hamViewPin) return true;
      const key = node.getAttribute('data-ham-key');
      return _hamViewPin.cands.some(c => c.shown && c.key === key);
    }
    // The same for a row an update has just put in, before the list is put
    // back: it shows when it is among the rows that did.
    function hamRowAmongShown(node) {
      const panel = hamViewPinPanel();
      if (!_hamViewPin || !panel || typeof node.compareDocumentPosition !== 'function') return true;
      const shown = new Set(_hamViewPin.cands.filter(c => c.shown).map(c => c.key));
      const rows = Array.from(panel.querySelectorAll('.ham-row[data-ham-key]')).filter(n => shown.has(n.getAttribute('data-ham-key')));
      return rows.some(n => node.compareDocumentPosition(n) & 2) && rows.some(n => node.compareDocumentPosition(n) & 4);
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
      // list having come into view. A place that was lost is not nothing:
      // the rows can be back in this very change.
      if (!_hamViewPin && !_hamViewPinLost) {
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
      if (records.every(tick)) { hamViewPinApply(); return; }
      hamViewPinKick();
    }

    function initHamViewPin() {
      if (_hamViewPinObserver || typeof MutationObserver === 'undefined') return;
      // Mutation callbacks run as a microtask after the script that changed
      // the DOM and before the browser paints, so the correction lands in
      // the same frame as the change.
      _hamViewPinObserver = new MutationObserver(hamViewPinMutated);
      _hamViewPinObserver.observe(document.body || document.documentElement, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['class', 'style', 'hidden', 'open'] });
      // The viewer's own scrolling picks new rows to hold; a correction's
      // scroll event re-measures too, which is harmless.
      // Caught on the way down: the window's scroll and the scroll of the
      // monitor's own box (an element's scroll event does not bubble).
      document.addEventListener('scroll', function(e) {
        const t = e.target;
        if (t !== document && t !== hamViewPinScroller()) return;
        hamViewPinScrolled(t !== document);
      }, { capture: true, passive: true });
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
      document.addEventListener('focusin', function(e) { hamViewPinTurn(!!(e.target && e.target.closest && e.target.closest('#activity-monitor-panel .ham-row'))); }, true);
      document.addEventListener('pointerdown', function(e) {
        const row = e.target && e.target.closest ? e.target.closest('#activity-monitor-panel .ham-row[data-ham-key]') : null;
        if (!row) return;
        _hamViewPinTouched = { key: row.getAttribute('data-ham-key'), at: performance.now() };
        hamViewPinTurn(true);
      }, { capture: true, passive: true });
      // Pressed from the keyboard, or by an assistive tool: no pointer comes first.
      document.addEventListener('click', function(e) {
        const row = e.isTrusted !== false && e.target && e.target.closest ? e.target.closest('#activity-monitor-panel .ham-row[data-ham-key]') : null;
        if (!row) return;
        _hamViewPinTouched = { key: row.getAttribute('data-ham-key'), at: performance.now() };
        hamViewPinTurn(true);
      }, { capture: true, passive: true });
      hamViewPinCapture();
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initHamViewPin);
      else queueMicrotask(initHamViewPin);
    }
