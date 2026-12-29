    // The merge train pill's popover (hivecommons/hive#27656): the train's
    // length summary and the files more than one of its pull requests
    // changes. The words are tracker-preparation.js's
    // (stageTrackerMergeTrainPopHtml); this file opens and closes it. It
    // opens on hover, on keyboard focus and on a tap, and closes on Escape,
    // on a scroll, on a resize and on a press away.
    const STAGE_TRACKER_TRAIN_POP_LEAVE_MS = 250;
    const STAGE_TRACKER_TRAIN_POP_PRESS_FOCUS_MS = 1500;
    const STAGE_TRACKER_TRAIN_POP_MARGIN = 8;
    var _stageTrackerTrainPop = null;
    var _stageTrackerTrainPopWired = false;
    function stageTrackerTrainPopTrigger(key) {
      if (typeof document === 'undefined' || !key) return null;
      for (const b of document.querySelectorAll('.ham-train-pop-trigger')) if (b.dataset.hamTrainPop === key) return b;
      return null;
    }
    function stageTrackerTrainPopClose(refocus) {
      const p = _stageTrackerTrainPop;
      if (!p) return;
      _stageTrackerTrainPop = null;
      clearTimeout(p.timer);
      document.removeEventListener('pointerdown', p.onAway, true);
      document.removeEventListener('keydown', p.onKey, true);
      window.removeEventListener('resize', p.onAway);
      window.removeEventListener('scroll', p.onAway, true);
      if (p.el.parentNode) p.el.parentNode.removeChild(p.el);
      const trig = stageTrackerTrainPopTrigger(p.key);
      if (trig) trig.setAttribute('aria-expanded', 'false');
      if (refocus && trig && typeof trig.focus === 'function') {
        trig._hamTrainRefocus = true;
        try { trig.focus({ preventScroll: true }); } finally { trig._hamTrainRefocus = false; }
      }
    }
    // Open the popover under its pill. It is fixed to the viewport and
    // appended to the body, so it changes neither the header's size nor the
    // page's scroll position. Hover opens it unpinned; focus or a tap pins it.
    function stageTrackerTrainPopOpen(trigger, pin) {
      const key = trigger && trigger.dataset ? trigger.dataset.hamTrainPop : '';
      if (!key) return;
      if (_stageTrackerTrainPop && _stageTrackerTrainPop.key === key) {
        if (pin) _stageTrackerTrainPop.pinned = true;
        clearTimeout(_stageTrackerTrainPop.timer);
        return;
      }
      stageTrackerTrainPopClose(false);
      const m = _stageTrackerMergeTrainModes.find(e => stageTrackerMergeTrainKey(e) === key) || null;
      const tpl = document.createElement('template');
      tpl.innerHTML = stageTrackerMergeTrainPopHtml(m);
      const el = tpl.content.firstElementChild;
      document.body.appendChild(el);
      const r = trigger.getBoundingClientRect(), gap = STAGE_TRACKER_TRAIN_POP_MARGIN;
      const left = Math.max(gap, Math.min(r.left, window.innerWidth - el.offsetWidth - gap));
      const below = r.bottom + gap / 2, fits = below + el.offsetHeight + gap <= window.innerHeight;
      el.style.setProperty('left', left + 'px');
      el.style.setProperty('top', Math.max(gap, fits ? below : r.top - el.offsetHeight - gap / 2) + 'px');
      trigger.setAttribute('aria-expanded', 'true');
      const p = { el, key, pinned: !!pin, timer: 0 };
      p.onAway = e => {
        if (e.target && e.target.nodeType === 1 && el.contains(e.target)) return; // its own list scrolls inside it
        if (e.type === 'pointerdown' && e.target.closest && e.target.closest('.ham-train-pop-trigger') === stageTrackerTrainPopTrigger(key)) return;
        // The view pin's own correction inside the monitor's box keeps the
        // rows, and the header this pill is on, where they were.
        if (e.type === 'scroll' && typeof hamViewPinSelfScrolling === 'function' && hamViewPinSelfScrolling()) return;
        stageTrackerTrainPopClose(false);
      };
      p.onKey = e => { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); stageTrackerTrainPopClose(true); } };
      el.addEventListener('pointerenter', () => clearTimeout(p.timer));
      el.addEventListener('pointerleave', () => stageTrackerTrainPopLeave());
      document.addEventListener('pointerdown', p.onAway, true);
      document.addEventListener('keydown', p.onKey, true);
      window.addEventListener('resize', p.onAway);
      window.addEventListener('scroll', p.onAway, true);
      _stageTrackerTrainPop = p;
    }
    // The pointer left the pill or the popover: close after a beat unless it
    // is pinned or the pointer is back over either. Rows are drawn again on
    // every poll, so the pill is looked up afresh by its key.
    function stageTrackerTrainPopLeave() {
      const p = _stageTrackerTrainPop;
      if (!p || p.pinned) return;
      clearTimeout(p.timer);
      p.timer = setTimeout(() => {
        const q = _stageTrackerTrainPop;
        if (!q || q.pinned) return;
        const trig = stageTrackerTrainPopTrigger(q.key);
        if (q.el.matches(':hover') || (trig && trig.matches(':hover'))) { stageTrackerTrainPopLeave(); return; }
        stageTrackerTrainPopClose(false);
      }, STAGE_TRACKER_TRAIN_POP_LEAVE_MS);
    }
    // One set of delegated listeners for every pill the page draws. A press
    // focuses the pill before its click lands; that focus leaves the opening
    // to the click, so a tap does not open and close in one gesture.
    function stageTrackerTrainPopWire() {
      if (_stageTrackerTrainPopWired || typeof document === 'undefined' || typeof document.addEventListener !== 'function') return;
      _stageTrackerTrainPopWired = true;
      const pill = e => (e.target && e.target.closest ? e.target.closest('.ham-train-pop-trigger') : null);
      let pressed = null;
      document.addEventListener('pointerover', e => { const b = pill(e); if (b && e.pointerType !== 'touch') stageTrackerTrainPopOpen(b, false); });
      document.addEventListener('pointerout', e => { if (pill(e)) stageTrackerTrainPopLeave(); });
      document.addEventListener('pointerdown', e => { const b = pill(e); pressed = b ? { b, at: Date.now() } : null; });
      document.addEventListener('focusin', e => {
        const b = pill(e);
        if (!b || b._hamTrainRefocus) return;
        if (pressed && pressed.b === b && Date.now() - pressed.at < STAGE_TRACKER_TRAIN_POP_PRESS_FOCUS_MS) return;
        stageTrackerTrainPopOpen(b, true);
      });
      document.addEventListener('click', e => {
        const b = pill(e);
        pressed = null;
        if (!b) return;
        e.preventDefault();
        if (_stageTrackerTrainPop && _stageTrackerTrainPop.key === b.dataset.hamTrainPop && _stageTrackerTrainPop.pinned) { stageTrackerTrainPopClose(false); return; }
        stageTrackerTrainPopOpen(b, true);
      });
    }
