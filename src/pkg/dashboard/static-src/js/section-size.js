    // ── Fixed-size dashboard sections ───────────────────────────────────
    // The sizes themselves are set before the first paint (js/section-boot.js).
    // This part gives each section its drag bar, keeps the reader's place
    // inside a section while its content changes, and remembers the boxes
    // for the next load (hivecommons/hive#27640).
    const SECTION_RESIZE_CLASS = 'sec-resize';
    // The measured width of a section box's scrollbar, for the style sheet.
    const SECTION_GUTTER_VAR = '--sec-gutter-w';
    const SECTION_GUTTER_PROBE_CLASS = 'sec-gutter-probe';
    const SECTION_GUTTER_MAX_PX = 24;
    const SECTION_RESIZE_KEY_STEP_PX = 24;
    const SECTION_RESIZE_KEY_BIG_STEP_PX = 120;
    const SECTION_BOX_SAVE_DELAY_MS = 400;
    const SECTION_POPULATED_CHECK_MS = 250;
    // The page counts as populated once nothing has been waiting to load or
    // draw for this long.
    const SECTION_POPULATED_QUIET_MS = 1500;
    const SECTION_ANCHOR_MIN_DELTA_PX = 1;
    // How long after a wheel turn or a key press a section's scrolling is
    // still the reader's (smooth scrolling runs on after the input), and how
    // long after a touch (momentum runs on after the finger lifts).
    const SECTION_INPUT_SCROLL_MS = 1500;
    const SECTION_TOUCH_MOMENTUM_MS = 4000;
    const SECTION_INPUT_EVENTS = ['wheel', 'keydown', 'pointerdown', 'pointerup', 'pointercancel', 'touchstart', 'touchmove', 'touchend', 'touchcancel', 'click'];
    const SECTION_SCROLL_KEYS = ['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', 'Tab'];
    // Opened detail counts as on screen while this much of it shows.
    const SECTION_REVEAL_MIN_PX = 120;
    let _sectionInput = { at: -Infinity, touch: false, down: false };
    // When the focus last moved, and how long after it a scroll is still the
    // browser bringing the focused element into view.
    let _sectionFocusAt = -Infinity;
    const SECTION_FOCUS_SCROLL_MS = 250;
    let _sectionSizes = {};
    let _sectionBoxes = {};
    let _sectionBoxReleased = {};
    let _sectionBoxNotices = 0;
    const _sectionBoxSeenCollapsed = {};
    let _sectionBoxSaveTimer = 0;
    let _sectionPopulated = false;
    let _sectionPopulatedQuietSince = 0;
    let _sectionResizeDrag = null;
    let _sectionGutterPx = -1;
    const _sectionAnchors = new Map();
    const _sectionPopulatedWaiters = [];

    // False too when the boot part has not run (the main script evaluated by
    // itself): everything here then stands down.
    function sectionSizeOn() {
      return typeof document !== 'undefined' && typeof SECTION_SIZED_CLASS !== 'undefined' && document.documentElement.classList.contains(SECTION_SIZED_CLASS);
    }
    // One section at a time (js/one-section.js): the section on screen fills
    // the window, so there is no height to drag and no box to remember.
    function sectionFills() { return typeof oneSectionOn === 'function' && oneSectionOn(); }
    function sectionSizeIds() { return Object.keys(SECTION_SIZE_DEFAULT_PX); }
    // The fixed-size section an element scrolls in, or null when it scrolls
    // with the page (sizing is off, the section is collapsed, or the element
    // is outside every section).
    function sectionScrollerOf(el) {
      if (!sectionSizeOn() || !el || !el.closest) return null;
      const sec = el.closest('[data-dashboard-section]');
      if (!sec || !sec.parentElement || sec.parentElement.id !== 'hive-dashboard-root') return null;
      if (sec.classList.contains('collapsed') || !sec.getClientRects().length) return null;
      return sec;
    }
    // Scroll whatever holds `el` by delta pixels: its section when the section
    // is a fixed-size box, the window otherwise. Returns the pixels moved.
    function sectionScrollBy(el, delta) {
      const sec = sectionScrollerOf(el);
      if (sec) {
        const before = sec.scrollTop;
        sec.scrollTop = before + delta;
        // Moved on purpose: this is the place to hold from here, or the
        // section's own anchor would undo it.
        if (!(typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding())) sectionAnchorCapture(sec);
        return sec.scrollTop - before;
      }
      const y = window.scrollY;
      window.scrollBy({ top: delta, left: 0, behavior: 'instant' });
      return window.scrollY - y;
    }

    // ---- the box's own scrollbar ---------------------------------------
    // Pure: the width a section box gives back to its content, from the
    // measured width of its scrollbar. 0 for overlay scrollbars (a phone, a
    // Mac trackpad), for a measurement that is not a number, and never more
    // than SECTION_GUTTER_MAX_PX (a scrollbar is not wider than that; a
    // larger figure is a broken measurement).
    function sectionGutterWidth(offsetWidth, clientWidth) {
      const w = Math.round(Number(offsetWidth) - Number(clientWidth));
      if (!isFinite(w) || w <= 0) return 0;
      return Math.min(w, SECTION_GUTTER_MAX_PX);
    }
    // Measure the scrollbar a section box draws and publish it for
    // css/section-size.css, which moves the box's right edge out by that
    // much so the rows inside are as wide as the page column. Returns the
    // pixels published.
    function sectionGutterApply() {
      if (!sectionSizeOn() || !document.body) return 0;
      const probe = document.createElement('div');
      probe.className = SECTION_GUTTER_PROBE_CLASS;
      document.body.appendChild(probe);
      const w = sectionGutterWidth(probe.offsetWidth, probe.clientWidth);
      document.body.removeChild(probe);
      if (w !== _sectionGutterPx) {
        _sectionGutterPx = w;
        document.documentElement.style.setProperty(SECTION_GUTTER_VAR, w + 'px');
      }
      return w;
    }

    // ---- sizes --------------------------------------------------------
    function sectionSizeSave() {
      hivePrefs.set(SECTION_SIZE_KEY, Object.keys(_sectionSizes).length ? { v: SECTION_SIZE_VERSION, sizes: _sectionSizes } : null);
    }
    function sectionSizeRepaint() {
      sectionSizeStyleEl(SECTION_SIZE_STYLE_ID).textContent = sectionSizeCSS(_sectionSizes);
      sectionSizeIds().forEach(sectionResizeDescribe);
    }
    // px sets the reader's own height for a section; 0 returns it to the
    // recommended one.
    function sectionSizeSet(id, px) {
      const own = sectionSizeClamp(px);
      if (own) _sectionSizes[id] = own; else delete _sectionSizes[id];
      sectionSizeSave();
      sectionSizeRepaint();
      sectionBoxQueueSave();
    }
    function sectionSizeResetAll() {
      _sectionSizes = {};
      sectionSizeSave();
      sectionSizeRepaint();
    }
    function sectionSizeNow(sec) { return Math.round(sec.getBoundingClientRect().height); }

    // ---- the drag bar ---------------------------------------------------
    function sectionResizeName(sec) {
      return typeof dashboardLayoutCardName === 'function' ? dashboardLayoutCardName(sec) : sec.id;
    }
    function sectionResizeDescribe(id) {
      const sec = document.getElementById(id);
      const bar = sec && sec.querySelector(':scope > .' + SECTION_RESIZE_CLASS);
      if (!bar) return;
      const name = sectionResizeName(sec);
      bar.setAttribute('aria-label', 'Resize the ' + name + ' section');
      bar.setAttribute('aria-valuemin', String(SECTION_SIZE_MIN_PX));
      bar.setAttribute('aria-valuemax', String(SECTION_SIZE_MAX_PX));
      if (sec.getClientRects().length) bar.setAttribute('aria-valuenow', String(sectionSizeNow(sec)));
      bar.title = 'Drag to resize this section. Arrow keys resize it too; double-click or Enter returns it to the recommended height.';
    }
    // The bar is the section's last child. A section that redraws itself
    // whole (innerHTML) drops it, so it is put back on every child change.
    function sectionResizeEnsure(sec) {
      if (!sec || sectionFills()) return;
      let bar = sec.querySelector(':scope > .' + SECTION_RESIZE_CLASS);
      if (bar && sec.lastElementChild === bar) return;
      if (!bar) {
        bar = document.createElement('div');
        bar.className = SECTION_RESIZE_CLASS;
        bar.setAttribute('role', 'separator');
        bar.setAttribute('aria-orientation', 'horizontal');
        bar.setAttribute('tabindex', '0');
        bar.setAttribute('data-sec-resize', sec.id);
        bar.setAttribute('data-stop', '1');
      }
      sec.appendChild(bar);
      sectionResizeDescribe(sec.id);
    }
    function sectionResizeBar(target) {
      return target && target.closest ? target.closest('.' + SECTION_RESIZE_CLASS) : null;
    }
    function sectionResizeStart(ev, bar) {
      if (ev.button !== undefined && ev.button !== 0) return;
      const sec = bar.parentElement;
      if (!sec) return;
      ev.preventDefault();
      _sectionResizeDrag = { sec, bar, startY: ev.clientY, startH: sectionSizeNow(sec), h: 0 };
      try { bar.setPointerCapture(ev.pointerId); } catch (e) { /* synthetic event */ }
      bar.classList.add('dragging');
      document.body.classList.add('sec-resizing');
    }
    function sectionResizeMove(ev) {
      const d = _sectionResizeDrag;
      if (!d) return;
      ev.preventDefault();
      d.h = sectionSizeClamp(d.startH + (ev.clientY - d.startY));
      d.sec.style.setProperty('--sec-h', d.h + 'px');
      d.bar.setAttribute('aria-valuenow', String(d.h));
    }
    function sectionResizeEnd(save) {
      const d = _sectionResizeDrag;
      if (!d) return;
      _sectionResizeDrag = null;
      d.bar.classList.remove('dragging');
      document.body.classList.remove('sec-resizing');
      d.sec.style.removeProperty('--sec-h');
      if (save && d.h) sectionSizeSet(d.sec.id, d.h);
      else sectionResizeDescribe(d.sec.id);
    }
    function sectionResizeKey(ev, bar) {
      const sec = bar.parentElement;
      if (!sec) return;
      const step = ev.shiftKey ? SECTION_RESIZE_KEY_BIG_STEP_PX : SECTION_RESIZE_KEY_STEP_PX;
      let px = 0;
      if (ev.key === 'ArrowDown') px = sectionSizeNow(sec) + step;
      else if (ev.key === 'ArrowUp') px = sectionSizeNow(sec) - step;
      else if (ev.key === 'PageDown') px = sectionSizeNow(sec) + SECTION_RESIZE_KEY_BIG_STEP_PX;
      else if (ev.key === 'PageUp') px = sectionSizeNow(sec) - SECTION_RESIZE_KEY_BIG_STEP_PX;
      else if (ev.key === 'Home') px = SECTION_SIZE_MIN_PX;
      else if (ev.key === 'Enter') { ev.preventDefault(); sectionSizeSet(sec.id, 0); return; }
      else return;
      ev.preventDefault();
      sectionSizeSet(sec.id, Math.max(SECTION_SIZE_MIN_PX, px));
    }

    // ---- the reader's place inside a section -----------------------------
    // A section's content is redrawn as its data changes. Two things are
    // remembered for a section the reader has scrolled into:
    //   - the block at the top of what they see (the same fingerprint the
    //     page anchor uses, refresh.js), put back when content above it
    //     changed size;
    //   - where they scrolled to. A redraw that empties the section for a
    //     moment (innerHTML), or data that is short for one poll, makes the
    //     browser pull the scroll position back to the end of the shorter
    //     content, and a section that is hidden and shown again comes back
    //     at its top. That is not the reader scrolling: the position is
    //     kept and returned to as soon as the content is long enough again.
    // Pure: true when a scroll event on a section is the reader's own. Only
    // input scrolls for a reader: a wheel or scroll key just now, a finger or the
    // pointer still down, or the momentum that follows a touch. Everything
    // else moved the section without them: the browser pulling the position
    // back to the end of content that got shorter, or resetting it to the
    // top when a hidden section is shown again.
    function sectionScrollIsReaders(input, nowMs) {
      if (!input) return false;
      if (input.down) return true;
      const since = nowMs - input.at;
      return since >= 0 && since <= (input.touch ? SECTION_TOUCH_MOMENTUM_MS : SECTION_INPUT_SCROLL_MS);
    }
    // Pressing something is not scrolling (hivecommons/hive#27798): a click, a
    // tap, or Enter on a row re-renders the section, and a scroll position
    // the browser resets for that re-render is undone, not taken for the
    // reader's. A press therefore ends the reader's scrolling; it starts again
    // with a wheel turn, a moving finger, a scroll key, or a scroll while the
    // pointer is still down (the scrollbar, see sectionScrolled).
    function sectionInputNote(ev) {
      const t = ev.type, was = _sectionInput;
      const touch = t.indexOf('touch') === 0;
      const now = performance.now();
      if (t === 'pointerdown' || t === 'touchstart') _sectionInput = { at: -Infinity, touch: touch, down: true, moved: false };
      else if (t === 'click') _sectionInput = { at: -Infinity, touch: false, down: false };
      else if (t === 'touchmove') _sectionInput = { at: now, touch: true, down: true, moved: true };
      else if (t === 'touchend' || t === 'touchcancel') _sectionInput = { at: was.moved ? now : was.at, touch: true, down: false, moved: false };
      else if (t === 'pointerup' || t === 'pointercancel') _sectionInput = { at: was.at, touch: was.touch, down: false, moved: was.moved };
      else if (t === 'keydown') {
        const kind = sectionKeyKind(ev.key, ev.target);
        if (kind === 'scroll') _sectionInput = { at: now, touch: false, down: was.down, jump: true };
        else if (kind === 'press') _sectionInput = { at: -Infinity, touch: false, down: was.down };
      }
      else _sectionInput = { at: now, touch: false, down: was.down };
      if (_sectionInput.at === now && (t === 'wheel' || t === 'touchmove' || t === 'keydown')) sectionReaderScrolledAt.at = now;
    }
    // When the reader last scrolled themselves (-Infinity: not yet). A scroll
    // to something that was asked for earlier and only turned up now (a
    // linked item, the section in the address) stands down once they have.
    function sectionReaderScrolledAt() { return sectionReaderScrolledAt.at || -Infinity; }
    // Pure: what a key does to the scroll position: 'scroll' for the keys that
    // scroll (and any key typed into a field, whose caret is kept in view),
    // 'press' for Enter or Space on a control, '' for the rest.
    function sectionKeyKind(key, target) {
      const tag = target && target.tagName ? String(target.tagName).toUpperCase() : '';
      const type = tag === 'INPUT' ? String(target.type || '').toLowerCase() : '';
      const box = type === 'checkbox' || type === 'radio';
      if (target && (target.isContentEditable || tag === 'TEXTAREA' || (tag === 'INPUT' && !box))) return 'scroll';
      if (key === 'Enter') return 'press';
      if (key === ' ' || key === 'Spacebar') return box || (target && target.closest && target.closest('button, a, summary, select, [role="button"], [role="tab"]')) ? 'press' : 'scroll';
      return SECTION_SCROLL_KEYS.indexOf(key) >= 0 ? 'scroll' : '';
    }
    // Where positions in a section are measured from. With one section on
    // screen the window does not scroll: a notice that appears above the box
    // pushes the whole box down, and only the box can make up for it, so its
    // content is held against the screen. On the long page the window does
    // that, and content is held against its own box.
    function sectionOrigin(sec) { return typeof sectionFills === 'function' && sectionFills() ? 0 : sec.getBoundingClientRect().top; }
    function sectionAnchorCapture(sec) {
      if (!sec || !sec.isConnected) return;
      const top = sec.scrollTop;
      if (top <= 0) { _sectionAnchors.delete(sec.id); return; }
      const sr = sec.getBoundingClientRect();
      const block = typeof dashboardBlockAnchor === 'function' ? dashboardBlockAnchor(sec, Math.max(0, sr.top)) : null;
      _sectionAnchors.set(sec.id, { top, block, off: block ? block.top - sectionOrigin(sec) : 0 });
    }
    // A scroll the page itself asks for on the reader's behalf (a deep link to
    // a row, "show me this card") counts like their input for as long as a
    // smooth scroll runs. Every scrollIntoView goes through here (see
    // initSectionSize); code that sets scrollTop on a section itself calls
    // this first.
    function sectionScrollIntended() {
      _focusScrolledAt = performance.now();
      _sectionInput = { at: performance.now(), touch: false, down: _sectionInput.down, jump: true };
      // It is also where the reader is going: a reload place still being
      // held (js/page-place.js) lets go, as it does for their own input.
      if (typeof dashboardPlaceEnd === 'function') dashboardPlaceEnd();
    }
    // True while a section's scrolling is the reader's own (see above).
    function sectionReaderScrolling() { return sectionScrollIsReaders(_sectionInput, performance.now()); }
    // Some scrolling reaches the page with no input before it: a scrollbar in
    // a browser that reports no press on it, a screen reader, find in page.
    // The browser itself only ever pulls a section up: to its top, to the end
    // of content that got shorter, or to a place it had for a moment in
    // between. So a scroll down is the reader's, and so is a step up of less
    // than a screen that ends at neither. Undoing those threw a reader who
    // had reached the end of the list back to where they started. A focus
    // that brought its element into view is a script's, as is a place that is
    // still being restored.
    // Pure: from is where the section was, to where it is, max its end, view
    // its height.
    function sectionScrollStepIsReaders(from, to, max, view) {
      const step = to - from;
      if (step >= SECTION_ANCHOR_MIN_DELTA_PX) return true;
      return -step >= SECTION_ANCHOR_MIN_DELTA_PX && -step <= view && to > 0 && to < max - SECTION_ANCHOR_MIN_DELTA_PX;
    }
    // For a scroll that has just happened. When the scroll is the reader's, what
    // follows is theirs too, as after a wheel turn.
    function sectionScrollUnseen(sec, from) {
      if (!sec || performance.now() - _sectionFocusAt < SECTION_FOCUS_SCROLL_MS) return false;
      if (typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding()) return false;
      if (typeof _oneHold !== 'undefined' && _oneHold) return false;
      if (!sectionScrollStepIsReaders(from, sec.scrollTop, sec.scrollHeight - sec.clientHeight, sec.clientHeight)) return false;
      sectionReaderScrolledAt.at = performance.now();
      _sectionInput = { at: sectionReaderScrolledAt.at, touch: false, down: _sectionInput.down };
      return true;
    }
    // True when the reader's scrolling can have gone `px` in one step. A wheel
    // or a finger moves by less than a screen between two scroll events; only
    // a key, the scrollbar or a jump they asked for goes further. A box or a
    // window that lost its position while they were scrolling did not.
    function sectionReaderReached(px, view) {
      return sectionReaderScrolling() && (!!_sectionInput.jump || _sectionInput.down || !(px > view));
    }
    // A section scrolled: follow the reader, undo anything else.
    function sectionScrolled(sec) {
      const held = _sectionAnchors.get(sec.id);
      // The monitor's rows hold their own place while one is on screen.
      const pinned = sec.id === 'activity-monitor-section' && typeof hamViewPinCurrent === 'function' ? hamViewPinCurrent() : null;
      if (!sectionReaderScrolling()) sectionScrollUnseen(sec, pinned ? pinned.scrollY : held ? held.top : 0);
      if (sectionReaderScrolling() && (!held || sec.scrollTop > 0 || sectionReaderReached(held.top, sec.clientHeight))) {
        // The scrollbar: a smooth scroll runs on after the button is let go.
        if (_sectionInput.down) sectionReaderScrolledAt.at = _sectionInput.at = performance.now();
        sectionAnchorCapture(sec);
      } else sectionAnchorApply(sec);
    }
    // The reader asked for a section by name (its entry in the left menu): it
    // is shown from its top. The section is a scroll box of its own, so
    // scrolling the page to it is not enough. Whatever was holding a place in
    // it lets go: a reload place, the section's anchor, the monitor's row pin.
    // This is the new place, also for the next reload.
    function sectionToTop(sec) {
      if (!sec) return;
      if (typeof dashboardPlaceEnd === 'function') dashboardPlaceEnd();
      _sectionAnchors.delete(sec.id);
      sec.scrollTop = 0;
      if (sec.id === 'activity-monitor-section' && sectionScrollerOf(sec) && typeof hamViewPinToTop === 'function') hamViewPinToTop();
      if (typeof dashboardPlaceQueueSave === 'function') dashboardPlaceQueueSave();
    }
    // The place a section is held at, for the reload place (js/page-place.js)
    // to store: { top, block, off }, or null when it is at its top.
    function sectionAnchorOf(sec) {
      const a = sec && _sectionAnchors.get(sec.id);
      return a ? { top: Math.round(a.top), block: a.block ? { sel: a.block.sel, idx: a.block.idx, print: a.block.print } : null, off: Math.round(a.off * 10) / 10 } : null;
    }
    // Set by the reload place: the section is where the reader left it,
    // whatever its content is for now. Returns true when it is in place: on
    // the stored block when that is drawn, else at the stored position.
    function sectionAnchorRestore(sec, stored) {
      if (!sec || !stored || !(stored.top > 0)) return true;
      const a = { top: stored.top, block: stored.block || null, off: Number(stored.off) || 0 };
      _sectionAnchors.set(sec.id, a);
      const el = a.block && typeof dashboardBlockFind === 'function' ? dashboardBlockFind(sec, a.block) : null;
      const before = sec.scrollTop;
      const want = el ? before + (el.getBoundingClientRect().top - sectionOrigin(sec) - a.off) : a.top;
      if (Math.abs(want - before) >= SECTION_ANCHOR_MIN_DELTA_PX) sec.scrollTop = want;
      return Math.abs(sec.scrollTop - want) < SECTION_ANCHOR_MIN_DELTA_PX;
    }
    function sectionAnchorApply(sec) {
      // A tracker row on screen: the view pin holds the monitor. It is told
      // here of the changes it cannot see itself, a row that got taller or
      // shorter without a DOM write.
      if (sec && sec.id === 'activity-monitor-section' && typeof hamViewPinActive === 'function' && hamViewPinActive()) {
        return typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding() ? 0 : hamViewPinApply();
      }
      const a = sec && _sectionAnchors.get(sec.id);
      if (!a || !sec.isConnected || !sec.getClientRects().length) return 0;
      if (typeof dashboardPlaceHolding === 'function' && dashboardPlaceHolding()) return 0;
      const before = sec.scrollTop;
      const el = a.block && typeof dashboardBlockFind === 'function' ? dashboardBlockFind(sec, a.block) : null;
      let want = a.top;
      if (el) want = before + (el.getBoundingClientRect().top - sectionOrigin(sec) - a.off);
      if (Math.abs(want - before) < SECTION_ANCHOR_MIN_DELTA_PX) return 0;
      sec.scrollTop = want;
      // Where the block is now is where the reader is.
      if (el && Math.abs(sec.scrollTop - want) < SECTION_ANCHOR_MIN_DELTA_PX) a.top = sec.scrollTop;
      return sec.scrollTop - before;
    }

    // ---- focus moved by script --------------------------------------------
    // Every focus() on the dashboard passes preventScroll: a toast, a dialog
    // that closes or a poll that redraws the focused control must not scroll
    // the page to it (hivecommons/hive#27798). What the reader opens or steps
    // to with the keyboard still has to be seen, so within a moment of a click
    // or a key press the focused element is brought into view, by the least
    // that shows it, when it is not.
    const FOCUS_REVEAL_ACTED_MS = 1000;
    let _focusActedAt = -Infinity;
    // When a script last scrolled to something: it has chosen what to show, and
    // a focus() that follows, on that row or elsewhere, does not change it.
    let _focusScrolledAt = -Infinity;
    function focusActNote(ev) {
      if (ev.isTrusted === false) return; // el.click(): not the reader
      _focusActedAt = ev.type === 'click' || ev.type === 'keydown' ? performance.now() : -Infinity;
    }
    // True when el is outside what its scroll boxes and the window show.
    function focusHidden(el) {
      const r = el.getBoundingClientRect();
      if (!(r.height > 0)) return false;
      let top = 0, bottom = window.innerHeight;
      for (let p = el.parentElement; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
        const st = getComputedStyle(p);
        if ((st.overflowY === 'auto' || st.overflowY === 'scroll') && p.scrollHeight > p.clientHeight) {
          const b = p.getBoundingClientRect();
          top = Math.max(top, b.top); bottom = Math.min(bottom, b.bottom);
        }
        if (st.position === 'fixed') break;
      }
      return r.top < top - 1 && r.bottom < bottom || r.bottom > bottom + 1 && r.top > top;
    }
    function focusReveal(ev) {
      const el = ev.target;
      if (!el || !el.scrollIntoView || el._focusKeep || performance.now() - _focusActedAt > FOCUS_REVEAL_ACTED_MS) return;
      if (performance.now() - _focusScrolledAt < SECTION_INPUT_SCROLL_MS || !focusHidden(el)) return;
      el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
      _focusScrolledAt = -Infinity; // this one: the next arrow key steps on
    }

    // ---- scroll boxes inside a section, and opened detail ----------------
    // A few lists scroll inside their section (the knowledge facts, a repo's
    // issues, a model's PRs). A re-render that replaces such a box starts the
    // new one at its top. The boxes the reader has scrolled are noted as they
    // scroll, so a re-render can put them back without measuring anything else.
    // Kept on the function: a render may come before this part of the script
    // has run.
    function sectionInnerSet() { return sectionInnerSet.boxes || (sectionInnerSet.boxes = new Set()); }
    function sectionInnerNote(el) {
      if (el.scrollTop > 0 || el.scrollLeft > 0) sectionInnerSet().add(el); else sectionInnerSet().delete(el);
    }
    // Where a box is inside host: its selector and index, counted from the
    // nearest element above it with an id or a repo, so a repo card that moves
    // in the list keeps its own position.
    function sectionInnerPath(host, el) {
      const esc = function(v) { return (window.CSS && CSS.escape) ? CSS.escape(v) : String(v).replace(/[^\w-]/g, '\\$&'); };
      if (el.id) return { base: '', sel: '#' + esc(el.id), idx: 0 };
      const cls = typeof el.className === 'string' ? el.className.trim().split(/\s+/)[0] : '';
      const sel = el.tagName.toLowerCase() + (cls ? '.' + esc(cls) : '');
      const keyed = el.parentElement && el.parentElement.closest('[id], [data-repo]');
      const inside = keyed && keyed !== host && host.contains(keyed);
      const base = !inside ? '' : keyed.id ? '#' + esc(keyed.id) : '[data-repo="' + esc(keyed.getAttribute('data-repo')) + '"]';
      const root = inside ? host.querySelector(base) : host;
      return { base, sel, idx: root ? Array.prototype.indexOf.call(root.querySelectorAll(sel), el) : -1 };
    }
    // Run paint(), which re-renders host, and put every box the reader had
    // scrolled inside it back where it was.
    function sectionPaintKeep(host, paint) {
      const kept = [];
      sectionInnerSet().forEach(function(el) {
        if (!el.isConnected) { sectionInnerSet().delete(el); return; }
        if (el === host || !host.contains(el)) return;
        const top = el.scrollTop, left = el.scrollLeft;
        if (top > 0 || left > 0) kept.push({ el, top, left, path: sectionInnerPath(host, el) });
      });
      const out = paint();
      kept.forEach(function(k) {
        let el = k.el.isConnected ? k.el : null;
        if (!el && k.path.idx >= 0) {
          const root = k.path.base ? host.querySelector(k.path.base) : host;
          el = root ? root.querySelectorAll(k.path.sel)[k.path.idx] : null;
        }
        if (!el) return;
        if (el.scrollTop !== k.top) el.scrollTop = k.top;
        if (el.scrollLeft !== k.left) el.scrollLeft = k.left;
        sectionInnerNote(el);
      });
      return out;
    }
    // Pure: how far to scroll to bring detail that was just opened into view:
    // 0 while enough of it shows, else the least that shows all of it, or its
    // first screenful when it is taller than the view.
    function sectionRevealDelta(top, bottom, viewTop, viewBottom) {
      if (!(viewBottom > viewTop) || !(bottom > top)) return 0;
      const shows = Math.min(bottom, viewBottom) - Math.max(top, viewTop);
      if (shows >= Math.min(SECTION_REVEAL_MIN_PX, bottom - top, viewBottom - viewTop)) return 0;
      return top < viewTop ? top - viewTop : Math.min(bottom - viewBottom, top - viewTop);
    }
    // Bring detail the reader has just opened into view when it opened off
    // screen; otherwise nothing moves.
    function sectionReveal(el) {
      if (!el || !el.getClientRects || !el.getClientRects().length) return 0;
      const sec = sectionScrollerOf(el);
      const nav = document.getElementById('oc-topbar');
      let top = nav ? Math.max(0, nav.getBoundingClientRect().bottom) : 0, bottom = window.innerHeight;
      if (sec) {
        const s = sec.getBoundingClientRect();
        const bar = sec.querySelector(':scope > .' + SECTION_RESIZE_CLASS);
        const end = bar && bar.getClientRects().length ? bar.getBoundingClientRect().top : s.bottom;
        // The part of the box on screen, or the whole box when none of it is.
        if (Math.min(bottom, end) > Math.max(top, s.top)) { top = Math.max(top, s.top); bottom = Math.min(bottom, end); }
        else { top = s.top; bottom = end; }
      }
      const r = el.getBoundingClientRect();
      const delta = sectionRevealDelta(r.top, r.bottom, top, bottom);
      return delta ? sectionScrollBy(el, delta) : 0;
    }

    // ---- the boxes, remembered for the next load -------------------------
    function sectionBoxMeasure() {
      const boxes = {};
      sectionSizeIds().forEach(function(id) {
        const sec = document.getElementById(id);
        if (!sec) return;
        const shown = sec.getClientRects().length > 0;
        boxes[id] = { shown, collapsed: shown && sec.classList.contains('collapsed'), h: shown ? sectionSizeNow(sec) : 0 };
      });
      return boxes;
    }
    function sectionBoxSave() {
      _sectionBoxSaveTimer = 0;
      // Before the page has its data the boxes are still the remembered ones.
      if (!_sectionPopulated || !sectionSizeOn() || sectionFills()) return;
      // A hive that is restarting hides sections it will show again: not a
      // layout to come back to.
      if (typeof hiveWarmingUp === 'function' && hiveWarmingUp()) return;
      _sectionBoxes = sectionBoxMeasure();
      const order = typeof dashboardLayoutCurrent === 'function' ? dashboardLayoutCurrent().main : [];
      const notices = document.getElementById(SECTION_BOX_NOTICES_ID);
      const noticesH = notices && notices.getClientRects().length ? Math.round(notices.getBoundingClientRect().height) : 0;
      hivePrefs.set(SECTION_BOX_KEY, { v: SECTION_SIZE_VERSION, boxes: _sectionBoxes, notices: noticesH, order: order });
    }
    function sectionBoxQueueSave() {
      if (!_sectionBoxSaveTimer) _sectionBoxSaveTimer = setTimeout(sectionBoxSave, SECTION_BOX_SAVE_DELAY_MS);
    }
    // True when the section shows without the remembered box holding it open.
    function sectionBoxNatural(sec) {
      if (!sec || sec.hidden) return false;
      const inline = sec.style && sec.style.display === 'none';
      return !inline && !sec.classList.contains('dashboard-section-hidden') && !sec.classList.contains('hive-skin-hidden') && !sec.classList.contains('xp-section-hidden');
    }
    // Let go of the remembered box of every section that now stands on its
    // own; `all` lets go of the rest too (the page has its data).
    function sectionBoxRelease(all) {
      let changed = false;
      const drawn = !!window._lastStatus && !(typeof hiveWarmingUp === 'function' && hiveWarmingUp());
      Object.keys(_sectionBoxes).forEach(function(id) {
        if (_sectionBoxReleased[id]) return;
        const b = _sectionBoxes[id];
        const sec = document.getElementById(id);
        // A shown box is held until the section shows by itself; a collapsed
        // one until the section has been drawn collapsed.
        // A section the reader, the skin or the experience level hides is
        // hidden for good once the first status frame has been drawn; only one
        // waiting for its own data (hidden attribute, inline display) is not.
        const hiddenByChoice = !!sec && (sec.classList.contains('dashboard-section-hidden') || sec.classList.contains('hive-skin-hidden') || sec.classList.contains('xp-section-hidden'));
        // The reader (or the page, from their stored choice) collapsed a
        // section remembered open, or expanded one remembered collapsed: the
        // remembered box must not hold it at the other size.
        const isCollapsed = !!sec && sec.classList.contains('collapsed');
        if (isCollapsed) _sectionBoxSeenCollapsed[id] = true;
        const toggled = !!sec && b.shown && (b.collapsed ? (!isCollapsed && _sectionBoxSeenCollapsed[id] === true) : isCollapsed);
        if (toggled) { _sectionBoxReleased[id] = true; changed = true; return; }
        const ready = all || !sec || (drawn && (hiddenByChoice || (b.shown && sectionBoxNatural(sec) && b.collapsed === sec.classList.contains('collapsed'))));
        if (!ready) return;
        _sectionBoxReleased[id] = true;
        changed = true;
      });
      if (all && !_sectionBoxReleased[SECTION_BOX_NOTICES_ID]) { _sectionBoxReleased[SECTION_BOX_NOTICES_ID] = true; changed = true; }
      if (changed) sectionSizeStyleEl(SECTION_BOX_STYLE_ID).textContent = sectionBoxCSS(_sectionBoxes, _sectionBoxReleased, _sectionBoxNotices);
    }

    // ---- "the page has its data" ----------------------------------------
    // Pure: everything has been loaded and drawn once: the first status
    // frame, the deferred loaders, the tracker (when it is shown), and every
    // loader and draw that was waiting (loading counts those still on their
    // first round).
    function dashboardDrawnNow(st) {
      return !!st && !!st.status && !!st.deferredDone && !st.loading && !st.drawing && (!!st.tracker || !st.trackerShown);
    }
    // Pure: drawn, from a hive that is not restarting or still starting.
    function dashboardPopulatedNow(st) {
      return dashboardDrawnNow(st) && !st.warming;
    }
    let _sectionDeferredDone = false;
    let _sectionDrawn = false;
    // The loaders and draws seen waiting since the page started, and whether
    // each has finished once. The page polls for ever, so "nothing is
    // waiting" may never hold for long; "everything that was waiting has
    // been done once" does.
    const _sectionFirstRound = new Map();
    // Pure: note the keys waiting now in `seen` (key -> finished once) and
    // return how many of the keys seen so far have not finished once.
    function sectionFirstRoundPending(seen, waiting) {
      const now = new Set(waiting || []);
      now.forEach(function(k) { if (!seen.has(k)) seen.set(k, false); });
      let pending = 0;
      seen.forEach(function(done, k) {
        if (!done && !now.has(k)) { seen.set(k, true); return; }
        if (!done) pending++;
      });
      return pending;
    }
    // Work that waits because its section is not on screen (js/one-section.js)
    // is not work the page is still doing.
    function sectionWorkCounts(job) { return !(typeof oneSectionHoldsWork === 'function' && oneSectionHoldsWork(job)); }
    function sectionPopulatedState() {
      const monitor = document.getElementById('activity-monitor-section');
      const loading = typeof _dashboardBackgroundJobs !== 'undefined' ? Array.from(_dashboardBackgroundJobs.values()).filter(sectionWorkCounts).map(function(j) { return 'load:' + j.key; }) : [];
      const drawing = typeof _dashboardRenderJobs !== 'undefined' ? Array.from(_dashboardRenderJobs.values()).filter(sectionWorkCounts).map(function(j) { return 'draw:' + j.key; }) : [];
      const pending = sectionFirstRoundPending(_sectionFirstRound, loading.concat(drawing));
      return {
        status: !!window._lastStatus,
        deferredDone: _sectionDeferredDone || sectionFills(),
        loading: pending,
        drawing: 0,
        tracker: typeof _stageTrackerSig !== 'undefined' && !!_stageTrackerSig && typeof _stageTracker !== 'undefined' && !!_stageTracker && Array.isArray(_stageTracker.items),
        trackerShown: !!monitor && monitor.getClientRects().length > 0 && !monitor.classList.contains('collapsed'),
        warming: typeof hiveWarmingUp === 'function' && hiveWarmingUp(),
      };
    }
    function dashboardPopulated() { return _sectionPopulated; }
    // Runs fn once the page has its data (at once when it already has).
    function dashboardWhenPopulated(fn) {
      if (_sectionPopulated) fn(); else _sectionPopulatedWaiters.push(fn);
    }
    function sectionPopulatedTick() {
      if (_sectionPopulated) return;
      sectionBoxRelease(false);
      if (!_sectionDeferredDone && typeof _deferredLoadPromise !== 'undefined' && _deferredLoadPromise && !_deferredLoadPromise._secWatched) {
        _deferredLoadPromise._secWatched = true;
        const done = function() { _sectionDeferredDone = true; };
        _deferredLoadPromise.then(done, done);
      }
      const now = performance.now();
      const st = sectionPopulatedState();
      // Drawn: the placeholders have their content, whatever state the hive is in.
      if (!_sectionDrawn && dashboardDrawnNow(st)) { _sectionDrawn = true; document.documentElement.classList.remove(SECTION_BOOTING_CLASS); }
      if (!dashboardPopulatedNow(st)) { _sectionPopulatedQuietSince = 0; return; }
      if (!_sectionPopulatedQuietSince) { _sectionPopulatedQuietSince = now; return; }
      if (now - _sectionPopulatedQuietSince < SECTION_POPULATED_QUIET_MS) return;
      _sectionPopulated = true;
      dashboardClearInterval('section-populated');
      document.documentElement.classList.remove(SECTION_BOOTING_CLASS);
      sectionBoxRelease(true);
      sectionBoxQueueSave();
      _sectionPopulatedWaiters.splice(0).forEach(function(fn) { try { fn(); } catch (e) { console.error(e); } });
    }

    function initSectionSize() {
      ['click', 'keydown', 'wheel', 'touchmove'].forEach(function(type) { window.addEventListener(type, focusActNote, { capture: true, passive: true }); });
      document.addEventListener('focusin', focusReveal);
      document.addEventListener('focusin', function() { _sectionFocusAt = performance.now(); }, true);
      if (!sectionSizeOn()) return;
      _sectionSizes = sectionSizeParse(sectionSizeStored(SECTION_SIZE_KEY));
      _sectionBoxes = sectionFills() ? {} : sectionBoxParse(sectionSizeStored(SECTION_BOX_KEY));
      _sectionBoxNotices = sectionFills() ? 0 : sectionBoxNoticesParse(sectionSizeStored(SECTION_BOX_KEY));
      const root = document.getElementById('hive-dashboard-root');
      if (!root) return;
      // The order the sections stood in when the page was last seen. A skin
      // sets its order only once the hive has answered; until then the page
      // would stand in the default order and re-arrange under the reader.
      // Applied, never saved: the viewer's own layout is not touched.
      const stored = hivePrefs.get(SECTION_BOX_KEY, null);
      const order = stored && Array.isArray(stored.order) ? stored.order.filter(function(id) { return typeof id === 'string' && Object.prototype.hasOwnProperty.call(SECTION_SIZE_DEFAULT_PX, id); }) : [];
      if (order.length && typeof dashboardApplyLayout === 'function' && typeof dashboardLayoutNormalize === 'function' && !(typeof dashboardLayoutRead === 'function' && dashboardLayoutRead())) dashboardApplyLayout(dashboardLayoutNormalize({ main: order }));
      // Before the sections are first drawn; again on a resize, which is
      // also what a browser zoom or a change of scrollbar style arrives as.
      sectionGutterApply();
      window.addEventListener('resize', sectionGutterApply, { passive: true });
      const sections = sectionSizeIds().map(function(id) { return document.getElementById(id); }).filter(Boolean);
      sections.forEach(sectionResizeEnsure);
      if (typeof MutationObserver !== 'undefined') {
        const kids = new MutationObserver(function(records) {
          const seen = new Set();
          records.forEach(function(r) { if (r.target && r.target.nodeType === 1) seen.add(r.target); });
          seen.forEach(sectionResizeEnsure);
        });
        sections.forEach(function(sec) { kids.observe(sec, { childList: true }); });
        // Shown, hidden or collapsed: remember the boxes.
        const attrs = new MutationObserver(function(records) { sectionBoxQueueSave(); if (!_sectionPopulated) sectionBoxRelease(false); records.forEach(function(r) { sectionAnchorApply(r.target); }); });
        sections.forEach(function(sec) { attrs.observe(sec, { attributes: true, attributeFilter: ['class', 'style', 'hidden'] }); });
      }
      // Content that changes size inside a section: put the reader's block
      // back before the frame is painted.
      if (typeof ResizeObserver !== 'undefined') {
        const ro = new ResizeObserver(function(entries) {
          const seen = new Set();
          entries.forEach(function(e) { const sec = e.target.parentElement; if (sec) seen.add(sec); });
          seen.forEach(sectionAnchorApply);
        });
        // The box itself: a notice above it, or the browser's own bars, make it
        // taller or shorter without a change to anything inside it.
        const boxes = new ResizeObserver(function(entries) { entries.forEach(function(e) { sectionAnchorApply(e.target); }); });
        sections.forEach(function(sec) { boxes.observe(sec); });
        const watch = function(sec) { Array.prototype.forEach.call(sec.children, function(c) { if (!c.classList.contains(SECTION_RESIZE_CLASS)) ro.observe(c); }); };
        sections.forEach(watch);
        if (typeof MutationObserver !== 'undefined') {
          const added = new MutationObserver(function(records) { records.forEach(function(r) { if (r.target && r.target.nodeType === 1) { watch(r.target); sectionAnchorApply(r.target); } }); });
          sections.forEach(function(sec) { added.observe(sec, { childList: true }); });
        }
      }
      // The reader's own scrolling inside a section moves its anchor. Scroll
      // events do not bubble, so they are caught on the way down.
      document.addEventListener('scroll', function(ev) {
        const t = ev.target;
        if (t && t.nodeType === 1 && t.parentElement === root && t.hasAttribute('data-dashboard-section')) sectionScrolled(t);
        else if (t && t.nodeType === 1 && root.contains(t)) sectionInnerNote(t);
      }, { capture: true, passive: true });
      SECTION_INPUT_EVENTS.forEach(function(type) { window.addEventListener(type, sectionInputNote, { capture: true, passive: true }); });
      // scrollIntoView scrolls every box between the element and the window,
      // which is how a row inside a fixed-size section is brought into view.
      if (typeof Element !== 'undefined' && Element.prototype.scrollIntoView && !Element.prototype.scrollIntoView._hiveSection) {
        const nativeScrollIntoView = Element.prototype.scrollIntoView;
        const wrapped = function() { if (typeof oneSectionBringFor === 'function') oneSectionBringFor(this, performance.now() - _focusActedAt < SECTION_INPUT_SCROLL_MS); sectionScrollIntended(); return nativeScrollIntoView.apply(this, arguments); };
        wrapped._hiveSection = true;
        Element.prototype.scrollIntoView = wrapped;
      }
      root.addEventListener('pointerdown', function(ev) { const bar = sectionResizeBar(ev.target); if (bar) sectionResizeStart(ev, bar); });
      root.addEventListener('pointermove', sectionResizeMove);
      root.addEventListener('pointerup', function() { sectionResizeEnd(true); });
      root.addEventListener('pointercancel', function() { sectionResizeEnd(false); });
      root.addEventListener('dblclick', function(ev) { const bar = sectionResizeBar(ev.target); if (bar && bar.parentElement) sectionSizeSet(bar.parentElement.id, 0); });
      root.addEventListener('keydown', function(ev) { const bar = sectionResizeBar(ev.target); if (bar && ev.target === bar) sectionResizeKey(ev, bar); });
      dashboardSetInterval('section-populated', sectionPopulatedTick, SECTION_POPULATED_CHECK_MS);
      // The reload place (js/page-place.js) starts after this, in the same
      // turn; the sections are shown once it has put the scroll back.
      queueMicrotask(function() { document.documentElement.classList.add(SECTION_READY_CLASS); });
    }

    if (typeof document !== 'undefined') {
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initSectionSize);
      else queueMicrotask(initSectionSize);
    }
