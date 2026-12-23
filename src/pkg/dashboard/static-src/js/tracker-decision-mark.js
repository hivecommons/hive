    /* ---- An acted-on row keeps moving until it changes --------------------
       Owner (2026-12-23): "the animation on a chevron, after i 'let hive
       decide' has to stay active until the item changes chevron or status
       text in the chevron." The pending entries (tracker-actions.js) end with
       the request or after STAGE_TRACKER_ACTING_MAX_MS, so a row looked idle
       before its decision showed. A mark outlives them: it records which
       chevron was lit and what it said at the click, and the row wears
       .cue-awaiting until either differs from what the row draws now. A mark
       that runs out on an unchanged row stays, still, and the chevron's hover
       says so. */
    // The hive says a decision shows "within 30 min"; past that, stop.
    const STAGE_TRACKER_DECISION_MARK_MAX_MS = 30 * 60 * 1000;
    // sessionStorage, so a reload of this tab keeps the marks.
    const STAGE_TRACKER_DECISION_MARK_KEY = 'hive.tracker.decision-marks';
    // Row actions that change nothing on the row: this viewer's own follow,
    // and a rescan. Every other one marks its row.
    const STAGE_TRACKER_DECISION_UNMARKED = ['watch', 'unwatch', 'retry'];
    // The ones that settle a decision: every decide: verb, and the gate verbs
    // (the Simple view's Approve is one of them on a sentinel hold).
    const STAGE_TRACKER_DECISION_VERB_RE = /^(?:decide|gate):/;
    // The server's own word that a recorded decision is not taking effect.
    const STAGE_TRACKER_DECISION_ENDED_STATES = ['stuck', 'failed', 'blocked'];
    // A ticking clock ("Soaking · 4m left") is not a new status.
    const STAGE_TRACKER_DECISION_CLOCK_RE = /\d+\s*(?:min|[smhd])\b/g;

    // Item key → { at, raw, state, acted, decision, quiet, seen: { view: signature } }.
    // state is '' on a decision; on another action (a hold) a new label or
    // marker is the visible change too. quiet: no longer animating.
    let _stageTrackerDecisionMarks = stageTrackerDecisionMarksLoad();
    function stageTrackerDecisionMarksLoad() {
      try {
        const saved = JSON.parse(sessionStorage.getItem(STAGE_TRACKER_DECISION_MARK_KEY));
        const marks = {};
        for (const [key, m] of Object.entries(saved || {})) {
          if (!m || !(Number(m.at) > 0) || !m.seen || typeof m.seen !== 'object') continue;
          marks[key] = m;
          if (!m.quiet) stageTrackerDecisionMarkTimer(m);
        }
        return marks;
      } catch { return {}; }
    }
    function stageTrackerDecisionMarksSave() {
      try { sessionStorage.setItem(STAGE_TRACKER_DECISION_MARK_KEY, JSON.stringify(_stageTrackerDecisionMarks)); } catch { /* private mode / quota */ }
    }
    // An idle board may not render again: the limit has its own timer.
    function stageTrackerDecisionMarkTimer(mark) {
      setTimeout(() => stageTrackerPendingSync(document.getElementById('activity-monitor-panel')), Math.max(0, mark.at + STAGE_TRACKER_DECISION_MARK_MAX_MS - Date.now()) + 1);
    }

    // Pure: the payload's own stage and caption, for a row that is not drawn.
    function stageTrackerDecisionRaw(item) {
      return item ? (Number(item.stage) || 0) + '|' + (item.stage_slug || '') + '|' + (item.caption || '') : '';
    }
    // Pure: the server's newest action record behind a row (an issue's may be
    // on its one covering PR).
    function stageTrackerDecisionActed(item) {
      const linked = item && Array.isArray(item.linked_prs) ? item.linked_prs : [];
      return (item && item.last_operator_action) || (linked.length === 1 && linked[0].last_operator_action) || null;
    }
    // The two views word a chevron differently, so each has its own baseline.
    function stageTrackerDecisionView() {
      return typeof stageTrackerSimpleOn === 'function' && stageTrackerSimpleOn() ? 'simple' : 'detailed';
    }
    // What a drawn row says: the lit chevron's place in its strip and its
    // words. '' when the row has no strip.
    function stageTrackerDecisionSignature(node) {
      const strip = node.querySelector(':scope > .ham-strip-row');
      if (!strip) return '';
      const lit = strip.querySelector(':scope > .ham-strip > .ham-seg.active');
      if (!lit) return '-1|';
      const copy = lit.querySelector('.ham-chevron-copy, .ham-seg-t');
      const words = String((copy && copy.textContent) || '').replace(/\s+/g, ' ').trim();
      return Array.from(lit.parentNode.children).indexOf(lit) + '|' + words.replace(STAGE_TRACKER_DECISION_CLOCK_RE, '#');
    }
    // Drawn rows and sub-rows by item key.
    function stageTrackerDecisionNodes(el) {
      const nodes = {};
      if (!el || typeof el.querySelectorAll !== 'function') return nodes;
      for (const n of Array.from(el.querySelectorAll('[data-ham-key], [data-ham-sub-key]'))) nodes[n.getAttribute('data-ham-sub-key') || n.getAttribute('data-ham-key')] = n;
      return nodes;
    }

    // Start: called as the request is sent. true when the action's rows are
    // now marked.
    function stageTrackerDecisionMark(id, keys, now) {
      if (STAGE_TRACKER_DECISION_UNMARKED.indexOf(id) >= 0) return false;
      const decision = STAGE_TRACKER_DECISION_VERB_RE.test(String(id || ''));
      const el = document.getElementById('activity-monitor-panel');
      const nodes = stageTrackerDecisionNodes(el);
      for (const key of keys) {
        const item = stageTrackerItemByKey(_stageTracker, key);
        const mark = { at: typeof now === 'number' ? now : Date.now(), raw: stageTrackerDecisionRaw(item), state: decision ? '' : stageTrackerItemState(item), decision, quiet: false, acted: String((stageTrackerDecisionActed(item) || {}).at || ''), seen: {} };
        const sig = nodes[key] ? stageTrackerDecisionSignature(nodes[key]) : '';
        if (sig) mark.seen[stageTrackerDecisionView()] = sig;
        _stageTrackerDecisionMarks[key] = mark;
        stageTrackerDecisionMarkTimer(mark);
      }
      stageTrackerDecisionMarksSave();
      stageTrackerDecisionMarkSync(el);
      return true;
    }
    // Stop at once: the request failed, or the hive answered that nothing
    // will happen.
    function stageTrackerDecisionUnmark(keys) {
      for (const key of keys) delete _stageTrackerDecisionMarks[key];
      stageTrackerDecisionMarksSave();
      stageTrackerDecisionMarkSync(document.getElementById('activity-monitor-panel'));
    }

    // Pure: what the chevron's hover says once a mark went quiet.
    function stageTrackerDecisionQuietText(mark, now) {
      return (mark.decision ? 'Decision' : 'Action') + ' recorded ' + stageTrackerShortAgo(now - mark.at) + ' ago; the row has not changed yet';
    }
    // Has the row changed (or left the board) since the click? Records the
    // baseline of a view (or of a row drawn for the first time) while the
    // payload still reads as it did.
    function stageTrackerDecisionChanged(key, mark, item, node) {
      if (!item) return true;
      if (mark.state && stageTrackerItemState(item) !== mark.state) return true;
      const sig = node ? stageTrackerDecisionSignature(node) : '';
      const view = stageTrackerDecisionView();
      // Off this page or filtered out, but its chevron was seen: judged when
      // it is drawn again.
      if (mark.seen[view]) return !!sig && mark.seen[view] !== sig;
      if (stageTrackerDecisionRaw(item) !== mark.raw) return true;
      if (sig) { mark.seen[view] = sig; stageTrackerDecisionMarksSave(); }
      return false;
    }
    // Is it time to stop moving? At the limit, or when the server says the
    // recorded decision is not taking effect.
    function stageTrackerDecisionSpent(mark, item, now) {
      if (now - mark.at > STAGE_TRACKER_DECISION_MARK_MAX_MS) return true;
      const acted = stageTrackerDecisionActed(item);
      return !!acted && String(acted.at || '') !== mark.acted && STAGE_TRACKER_DECISION_ENDED_STATES.indexOf(acted.state) >= 0;
    }
    // The quiet line leads the lit chevron's hover (its title, and the
    // Detailed view's own tooltip); '' takes it away again.
    function stageTrackerDecisionHover(node, line) {
      const lit = node.querySelector(':scope > .ham-strip-row > .ham-strip > .ham-seg.active');
      if (!lit) return;
      const had = lit.getAttribute('data-ham-quiet');
      if (!line && had === null) return;
      if (had === null) lit.setAttribute('data-ham-quiet', lit.getAttribute('title') || '');
      const own = lit.getAttribute('data-ham-quiet');
      const title = [line, own].filter(Boolean).join(' · ');
      if (title) lit.setAttribute('title', title); else lit.removeAttribute('title');
      if (!line) lit.removeAttribute('data-ham-quiet');
      const tip = lit.querySelector('.ham-chevron-tip');
      if (!tip) return;
      const old = tip.querySelector('.ham-quiet-line');
      if (old) old.remove();
      if (line) {
        const el = document.createElement('span');
        el.className = 'ham-quiet-line';
        el.appendChild(document.createTextNode(line + ' · '));
        tip.insertBefore(el, tip.firstChild);
      }
    }
    // Run by stageTrackerPendingSync, so on every render: drop the marks whose
    // row changed, quiet the spent ones, and put the cue on the rows that
    // still wait. A settled action's own caption leaves with its mark; it must
    // not cover the new words.
    function stageTrackerDecisionMarkSync(el, now) {
      const at = typeof now === 'number' ? now : Date.now();
      const nodes = stageTrackerDecisionNodes(el);
      const d = _stageTracker;
      // No board yet (a reload before the first payload): nothing to compare.
      const board = !!d && d.status !== 'initializing' && Array.isArray(d.items);
      let dirty = false;
      for (const key of Object.keys(_stageTrackerDecisionMarks)) {
        const mark = _stageTrackerDecisionMarks[key];
        const item = board ? stageTrackerItemByKey(d, key) : null;
        if (board && stageTrackerDecisionChanged(key, mark, item, nodes[key])) { delete _stageTrackerDecisionMarks[key]; dirty = true; }
        else if (!mark.quiet && stageTrackerDecisionSpent(mark, item, at)) { mark.quiet = true; dirty = true; }
      }
      if (dirty) stageTrackerDecisionMarksSave();
      const moving = k => k in _stageTrackerDecisionMarks && !_stageTrackerDecisionMarks[k].quiet;
      for (const p of _stageTrackerPending) if (p.marked && p.key) p.keys = p.keys.filter(k => p.marked.indexOf(k) < 0 || moving(k));
      _stageTrackerPending = _stageTrackerPending.filter(p => p.keys.length);
      for (const key of Object.keys(nodes)) {
        const mark = _stageTrackerDecisionMarks[key];
        nodes[key].classList[moving(key) ? 'add' : 'remove']('cue-awaiting');
        stageTrackerDecisionHover(nodes[key], mark && mark.quiet ? stageTrackerDecisionQuietText(mark, at) : '');
      }
    }
